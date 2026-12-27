import { describe, expect, test } from "bun:test";
import { decideDelivery } from "./identity";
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

  test("treats missing edit time as oldest and applies the 72 hour key window to newer text", () => {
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
    expect(decideDelivery(before, newer, undefined, T0 + 71 * HOUR).kind).toBe("handled");
    expect(decideDelivery(before, newer, undefined, T0 + 73 * HOUR).kind).toBe("unseen");
    const after = found(projectRecords(BINDING, [completion(newer, shown)]));
    expect(decideDelivery(after, oldest, undefined, T0 + 100 * HOUR).kind).toBe("handled");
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
