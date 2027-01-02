import { describe, expect, test } from "bun:test";
import { decideDelivery, type HandledIdentity, joins } from "./identity";
import { createDeliveryCoordinator } from "./record-delivery";
import type { ConfirmedOutcome } from "./records";
import { projectRecords } from "./records";
import {
  BINDING,
  completion,
  deterministicStore,
  EFFECT,
  found,
  HOUR,
  immediate,
  PERSON,
  T0,
} from "./records-test-fixtures";
import { REPEAT_CASES } from "./repeat-cases";

const shown = { kind: "conversation", shown: true, effect: EFFECT } as const;

describe("corrected send identity", () => {
  test("admits newer text on the same attempt with another event and key and suppresses older text", () => {
    const newer = {
      ...PERSON,
      eventId: "edited-event",
      dedupeKey: "dispatch:comment:edited-publication",
      person: { ...PERSON.person, edited_at: "2026-12-27T12:01:00Z" },
    };
    const before = found(projectRecords(BINDING, [completion(PERSON, shown)]));
    expect(decideDelivery(before, newer, undefined, T0 + HOUR).kind).toBe("unseen");
    const after = found(
      projectRecords(BINDING, [
        completion(PERSON, shown),
        completion(newer, shown, "edited-completion"),
      ])
    );
    expect(decideDelivery(after, PERSON, undefined, T0 + 100 * HOUR).kind).toBe("handled");
  });

  test("treats missing edit time as oldest, and shows newer text at once, also under the same key", () => {
    const oldest = { ...PERSON, person: { ...PERSON.person, edited_at: undefined } };
    const newer = {
      ...PERSON,
      eventId: "edited-again",
      person: {
        ...PERSON.person,
        edited_at: "2026-12-27T12:01:00Z",
      },
    };
    const before = found(projectRecords(BINDING, [completion(oldest, shown)]));
    expect(decideDelivery(before, newer, undefined, T0 + 1).kind).toBe("unseen");
    const after = found(projectRecords(BINDING, [completion(newer, shown)]));
    expect(decideDelivery(after, oldest, undefined, T0 + 100 * HOUR).kind).toBe("handled");
    for (const edited_at of [undefined, "2026-12-27T11:59:00Z"]) {
      const older = {
        ...PERSON,
        eventId: "older-retry",
        person: { ...PERSON.person, attempt: 2, edited_at },
      };
      expect(decideDelivery(after, older, undefined, T0 + 71 * HOUR).kind).toBe("handled");
      expect(decideDelivery(after, older, undefined, T0 + 73 * HOUR).kind).toBe("unseen");
    }
  });

  test("keeps shown event identity forever from person send to ordinary copy and back", () => {
    const ordinary = { ...PERSON, person: undefined, dedupeKey: "dispatch:ordinary-copy" };
    const sendFirst = found(projectRecords(BINDING, [completion(PERSON, shown)]));
    expect(decideDelivery(sendFirst, ordinary, undefined, T0 + 73 * HOUR).kind).toBe("handled");
    const cardFirst = found(projectRecords(BINDING, [completion(ordinary, shown)]));
    expect(decideDelivery(cardFirst, PERSON, undefined, T0 + 73 * HOUR).kind).toBe("handled");
  });

  test("does not export a no display attempt event to an ordinary copy", () => {
    const ordinary = { ...PERSON, person: undefined, dedupeKey: "dispatch:ordinary-copy" };
    for (const kind of ["failed", "withdrawn", "passed-over"] as const) {
      const view = found(
        projectRecords(BINDING, [
          completion(PERSON, {
            kind,
            shown: false,
            reason: "no effect",
          }),
        ])
      );
      expect(decideDelivery(view, PERSON, undefined, T0 + 73 * HOUR).kind).toBe("handled");
      expect(decideDelivery(view, ordinary, undefined, T0 + HOUR).kind).toBe("unseen");
    }
  });
});

describe("versioned pending joins", () => {
  test("a late copy joins the message of its own mode alone", () => {
    const { person, ...message } = PERSON;
    const late = (mode: "aside" | "steer") => ({ ...message, lateMessage: { ...person, mode } });
    expect(joins(late("aside"), late("steer"))).toBe(false);
    expect(joins({ ...message, person: { ...person, mode: "steer" } }, late("steer"))).toBe(true);
  });

  test("waits for shown send then suppresses its ordinary event copy", async () => {
    const store = deterministicStore(false);
    const pending = Promise.withResolvers<ConfirmedOutcome>();
    const coordinator = createDeliveryCoordinator({ records: store.open(), now: () => T0 });
    let effects = 0;
    const first = coordinator.deliver({
      binding: BINDING,
      identity: PERSON,
      effect: () => {
        effects += 1;
        return { admitted: Promise.resolve(), effect: pending.promise };
      },
    });
    await first.admitted;
    const ordinary = coordinator.deliver({
      binding: BINDING,
      identity: { ...PERSON, person: undefined, dedupeKey: "dispatch:ordinary-copy" },
      effect: () => {
        effects += 1;
        return immediate(shown);
      },
    });
    pending.resolve(shown);
    await Promise.all([first.effect, ordinary.effect]);
    expect(effects).toBe(1);
  });

  test("rechecks failed pending attempt before admitting its ordinary event copy", async () => {
    const store = deterministicStore(false);
    const pending = Promise.withResolvers<ConfirmedOutcome>();
    const coordinator = createDeliveryCoordinator({ records: store.open(), now: () => T0 });
    let effects = 0;
    const first = coordinator.deliver({
      binding: BINDING,
      identity: PERSON,
      effect: () => {
        effects += 1;
        return { admitted: Promise.resolve(), effect: pending.promise };
      },
    });
    await first.admitted;
    const ordinary = coordinator.deliver({
      binding: BINDING,
      identity: { ...PERSON, person: undefined, dedupeKey: "dispatch:ordinary-copy" },
      effect: () => {
        effects += 1;
        return immediate(shown);
      },
    });
    pending.resolve({ kind: "failed", shown: false, reason: "did nothing" });
    await Promise.all([first.effect, ordinary.effect]);
    expect(effects).toBe(2);
  });

  test("admits pending newer same attempt text with another key after the first settles", async () => {
    const store = deterministicStore(false);
    const pending = Promise.withResolvers<ConfirmedOutcome>();
    const coordinator = createDeliveryCoordinator({ records: store.open(), now: () => T0 });
    let effects = 0;
    const first = coordinator.deliver({
      binding: BINDING,
      identity: PERSON,
      effect: () => {
        effects += 1;
        return { admitted: Promise.resolve(), effect: pending.promise };
      },
    });
    await first.admitted;
    const next = coordinator.deliver({
      binding: BINDING,
      identity: {
        ...PERSON,
        eventId: "edited-pending-event",
        dedupeKey: "dispatch:edited-pending-key",
        person: { ...PERSON.person, edited_at: "2026-12-27T12:05:00Z" },
      },
      effect: () => {
        effects += 1;
        return immediate(shown);
      },
    });
    pending.resolve(shown);
    await Promise.all([first.effect, next.effect]);
    expect(effects).toBe(2);
  });
});

describe("a second copy while the first is in work", () => {
  const effectsOf = async (
    held: HandledIdentity,
    next: HandledIdentity,
    outcome: ConfirmedOutcome
  ): Promise<readonly string[]> => {
    const store = deterministicStore(false);
    const pending = Promise.withResolvers<ConfirmedOutcome>();
    const coordinator = createDeliveryCoordinator({ records: store.open(), now: () => T0 });
    const effects: string[] = [];
    const first = coordinator.deliver({
      binding: BINDING,
      identity: held,
      effect: () => {
        effects.push("first");
        return { admitted: Promise.resolve(), effect: pending.promise };
      },
    });
    await first.admitted;
    const second = coordinator.deliver({
      binding: BINDING,
      identity: next,
      effect: () => {
        effects.push("second");
        return immediate(shown);
      },
    });
    pending.resolve(outcome);
    await Promise.all([first.effect, second.effect]);
    return effects;
  };

  for (const { name, held, next, hours, repeats } of REPEAT_CASES) {
    if (hours > 72 && !repeats) continue;
    test(`${name} ${repeats ? "waits for it and shows nothing" : "shows too"}`, async () => {
      expect(await effectsOf(held, next, shown)).toEqual(repeats ? ["first"] : ["first", "second"]);
    });
  }

  test("in another mode shows where the first one is passed over", async () => {
    const asked = { ...PERSON, person: { ...PERSON.person, mode: "btw" as const } };
    const sent = {
      ...PERSON,
      eventId: "sent",
      person: { ...PERSON.person, mode: "steer" as const },
    };
    const late = { kind: "passed-over", shown: false, reason: "a late side question" } as const;
    const { person: lateMessage, ...event } = sent;
    expect(await effectsOf(asked, sent, late)).toEqual(["first", "second"]);
    expect(await effectsOf(asked, { ...event, lateMessage }, late)).toEqual(["first", "second"]);
    expect(await effectsOf(asked, { ...asked, eventId: "asked-again" }, late)).toEqual(["first"]);
  });
});

describe("what a hidden copy leaves on record", () => {
  function deliveries(clock: { now: number }) {
    const store = deterministicStore(false);
    const coordinator = createDeliveryCoordinator({
      records: store.open(),
      now: () => clock.now,
    });
    let effects = 0;
    return {
      async deliver(identity: HandledIdentity, outcome: ConfirmedOutcome = shown) {
        const before = effects;
        await coordinator.deliver({
          binding: BINDING,
          identity,
          effect: () => {
            effects += 1;
            return immediate(outcome);
          },
        }).effect;
        return effects > before ? "handed over" : "hidden";
      },
      records: () => found(projectRecords(BINDING, store.raw)).completions,
    };
  }
  const attempt = (number: number): HandledIdentity => ({
    ...PERSON,
    eventId: `event-${number}`,
    person: { ...PERSON.person, attempt: number },
  });

  test("a later attempt hidden at 71 hours stays hidden, and starts no new 72 hours", async () => {
    const clock = { now: T0 };
    const { deliver, records } = deliveries(clock);
    expect(await deliver(attempt(1))).toBe("handed over");
    clock.now = T0 + 71 * HOUR;
    expect(await deliver(attempt(2))).toBe("hidden");
    expect(records().map(({ shown: seen }) => seen)).toEqual([true, false]);
    clock.now = T0 + 73 * HOUR;
    expect(await deliver(attempt(2))).toBe("hidden");
    expect(await deliver(attempt(1))).toBe("hidden");
    expect(records()).toHaveLength(2);
    expect(await deliver(attempt(3))).toBe("handed over");
  });

  const showing: HandledIdentity = {
    sessionId: BINDING.sessionId,
    source: "dispatch",
    eventId: "event-by-two-routes",
    dedupeKey: "dispatch:session:1",
  };
  const silent: HandledIdentity = { ...showing, dedupeKey: "dispatch:issue:1", silent: true };
  const nobody = { kind: "passed-over", shown: false, reason: "shows to nobody" } as const;

  test("a silent copy does not hide the copy that shows, and a second silent one adds no record", async () => {
    const { deliver, records } = deliveries({ now: T0 });
    expect(await deliver(silent, nobody)).toBe("handed over");
    expect(await deliver(silent, nobody)).toBe("hidden");
    expect(records()).toHaveLength(1);
    expect(await deliver(showing)).toBe("handed over");
    expect(await deliver(showing)).toBe("hidden");
    expect(await deliver(silent, nobody)).toBe("hidden");
    expect(records()).toHaveLength(2);
  });

  test("a silent copy after the one that shows is a repeat of it", async () => {
    const { deliver, records } = deliveries({ now: T0 });
    expect(await deliver(showing)).toBe("handed over");
    expect(await deliver(silent, nobody)).toBe("hidden");
    expect(records()).toHaveLength(1);
  });
});

test.each([
  [
    "an earlier release",
    {
      kind: "legacy-unknown",
      shown: "unknown",
      evidence: { kind: "conversation", effect: EFFECT },
    },
    ["told"],
  ],
  ["this build", shown, []],
] as const)(
  "the sender of a Retry that stays hidden is told where %s showed the message",
  async (_, outcome, expected) => {
    const store = deterministicStore(false);
    const records = store.open();
    await records.append(BINDING, [
      {
        ...completion(PERSON, shown),
        payload: { identity: PERSON, confirmation: "confirmed", outcome },
      },
    ]);
    const told: string[] = [];
    const coordinator = createDeliveryCoordinator({ records, now: () => T0 + HOUR });
    const retry = coordinator.deliver({
      binding: BINDING,
      identity: {
        ...PERSON,
        eventId: "retry",
        person: { ...PERSON.person, attempt: 2 },
      },
      effect: () => {
        throw new Error("the Retry must stay hidden");
      },
      tellHidden: async () => {
        told.push("told");
      },
    });
    await retry.effect;
    expect(told).toEqual([...expected]);
  }
);
