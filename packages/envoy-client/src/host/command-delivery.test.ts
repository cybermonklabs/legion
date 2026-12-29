import { describe, expect, test } from "bun:test";
import type { HandledIdentity } from "./identity";
import { createDeliveryCoordinator, type DeliveryRequest } from "./record-delivery";
import type { CommandPayload, ConfirmedHostRecords, ConfirmedOutcome, HostRecord } from "./records";
import {
  ANSWER,
  BINDING,
  deterministicStore,
  found,
  HOUR,
  immediate,
  PERSON,
  retryGate,
  T0,
} from "./records-test-fixtures";

const answer: ConfirmedOutcome = { kind: "answered-command", shown: false, answer: ANSWER };
const initialization: HostRecord = {
  format: 1,
  required: true,
  ...BINDING,
  id: "initial",
  recordedAt: T0 - 1,
  kind: "initialization",
  payload: { firstUpgradedAt: T0 - 1, checkpoint: { sources: [] } },
};

type GuardedCommand = NonNullable<DeliveryRequest<ConfirmedOutcome>["command"]>;

describe("durable command boundaries", () => {
  test("commits launch reservation before effect and never launches again after lost result at 73 hours", async () => {
    const store = deterministicStore(false);
    await store.open().append(BINDING, [initialization]);
    let launches = 0;
    const coordinator = createDeliveryCoordinator({ records: store.open(), now: () => T0 });
    const work = coordinator.deliver({
      binding: BINDING,
      identity: PERSON,
      command: { text: "!once", authoritativeCreatedAt: T0 },
      effect: () => {
        launches += 1;
        return {
          admitted: Promise.resolve(),
          effect: (async () => {
            expect([...found(await store.open().read(BINDING)).commands.values()][0]?.state).toBe(
              "started"
            );
            throw new Error("result lost");
          })(),
        };
      },
    });
    await expect(work.effect).rejects.toThrow("result lost");
    const restarted = createDeliveryCoordinator({
      records: store.open(),
      now: () => T0 + 73 * HOUR,
    });
    const again: readonly [HandledIdentity, CommandPayload["state"]][] = [
      [{ ...PERSON, eventId: "attempt-2", person: { ...PERSON.person, attempt: 2 } }, "started"],
      [
        {
          ...PERSON,
          eventId: "other-mode",
          dedupeKey: "dispatch:comment:other-mode",
          person: { ...PERSON.person, mode: "steer" },
        },
        "started",
      ],
      [
        {
          ...PERSON,
          eventId: "corrected",
          dedupeKey: "dispatch:comment:corrected",
          person: { ...PERSON.person, edited_at: "2026-12-27T12:01:00Z" },
        },
        "result-not-known",
      ],
    ];
    for (const [identity, state] of again) {
      let recovered = 0;
      const outcome = await restarted.deliver({
        binding: BINDING,
        identity,
        command: { text: "!once", authoritativeCreatedAt: T0 + 73 * HOUR },
        effect: () => {
          launches += 1;
          return immediate(answer);
        },
        recoverCommand: (command) => {
          expect(command.state).toBe(state);
          recovered += 1;
          return immediate({ kind: "failed", shown: false, reason: "told as not known" });
        },
      }).effect;
      expect({ kind: outcome.kind, launches, recovered }).toEqual({
        kind: "failed",
        launches: 1,
        recovered: 1,
      });
    }
  });

  test.each([
    {
      saved: "command state",
      record: {
        kind: "command-state",
        payload: { identity: PERSON, command: "!once", state: "answered", answer: ANSWER },
      },
    },
    {
      saved: "completion",
      record: {
        kind: "completion",
        payload: { identity: PERSON, confirmation: "confirmed", outcome: answer },
      },
    },
  ] as const)(
    "a Retry of a command answered in its $saved gets that answer, without launch or repeated Dispatch recovery",
    async ({ record }) => {
      const store = deterministicStore(false);
      await store
        .open()
        .append(BINDING, [
          initialization,
          { format: 1, required: true, ...BINDING, id: "answered", recordedAt: T0, ...record },
        ]);
      let launches = 0;
      let recoveries = 0;
      const coordinator = createDeliveryCoordinator({
        records: store.open(),
        now: () => T0 + 100 * HOUR,
      });
      expect(
        await coordinator.deliver({
          binding: BINDING,
          identity: { ...PERSON, eventId: "again", person: { ...PERSON.person, attempt: 9 } },
          effect: () => {
            launches += 1;
            return immediate(answer);
          },
          recoverCommand: () => {
            recoveries += 1;
            return immediate(answer);
          },
        }).effect
      ).toEqual(answer);
      expect(launches).toBe(0);
      expect(recoveries).toBe(0);
    }
  );

  const correctedRetry = (eventId: string): HandledIdentity => ({
    ...PERSON,
    eventId,
    person: { ...PERSON.person, attempt: 2, edited_at: "2026-12-27T12:01:00Z" },
  });
  const saved = { format: 1, required: true, ...BINDING, recordedAt: T0 } as const;

  test.each(["withdrawn", "refused"] as const)(
    "a command that was %s before it started runs in a Retry with corrected words, and once",
    async (kind) => {
      const store = deterministicStore(false);
      await store.open().append(BINDING, [
        initialization,
        {
          ...saved,
          id: "queued",
          kind: "command-state",
          payload: { identity: PERSON, command: "!onec", state: "queued" },
        },
        {
          ...saved,
          id: "ended",
          kind: "completion",
          payload: {
            identity: PERSON,
            confirmation: "confirmed",
            outcome: { kind, shown: false, reason: "it never started" },
          },
        },
      ]);
      let launches = 0;
      const coordinator = createDeliveryCoordinator({
        records: store.open(),
        now: () => T0 + HOUR,
      });
      for (const eventId of ["retry", "retry-again"]) {
        const outcome = await coordinator.deliver({
          binding: BINDING,
          identity: correctedRetry(eventId),
          command: { text: "!once", authoritativeCreatedAt: T0 + HOUR },
          effect: () => {
            launches += 1;
            return immediate(answer);
          },
        }).effect;
        expect(outcome).toEqual(answer);
      }
      expect(launches).toBe(1);
    }
  );

  test.each([{ state: "started" }, { state: "answered", answer: ANSWER }] as const)(
    "a Retry whose corrected words are no command shows, though the command was $state",
    async (command) => {
      const store = deterministicStore(false);
      await store.open().append(BINDING, [
        initialization,
        {
          ...saved,
          id: "command",
          kind: "command-state",
          payload: { identity: PERSON, command: "!once", ...command },
        },
      ]);
      let effects = 0;
      const coordinator = createDeliveryCoordinator({
        records: store.open(),
        now: () => T0 + HOUR,
      });
      await coordinator.deliver({
        binding: BINDING,
        identity: correctedRetry("retry"),
        effect: () => {
          effects += 1;
          return immediate({ kind: "passed-over", shown: false, reason: "the words were shown" });
        },
      }).effect;
      expect(effects).toBe(1);
    }
  );

  test("holds failed reservation save before launch and preserves original binding", async () => {
    const store = deterministicStore(false);
    await store.open().append(BINDING, [initialization]);
    store.setOutage("append");
    const retry = retryGate();
    let launches = 0;
    const coordinator = createDeliveryCoordinator({
      records: store.open(),
      now: () => T0,
      awaitRetry: retry.awaitRetry,
    });
    const work = coordinator.deliver({
      binding: BINDING,
      identity: PERSON,
      command: { text: "!once", authoritativeCreatedAt: T0 },
      effect: () => {
        launches += 1;
        return immediate(answer);
      },
    });
    await retry.blocked;
    expect(launches).toBe(0);
    store.setOutage();
    retry.release();
    await work.effect;
    expect(launches).toBe(1);
  });
});

describe("guarded command start", () => {
  test("Stop before reservation leaves no started command and a new attempt can run", async () => {
    const store = deterministicStore(false);
    await store.open().append(BINDING, [initialization]);
    let launches = 0;
    const withdrawn: ConfirmedOutcome = {
      kind: "withdrawn",
      shown: false,
      reason: "Stop before start",
    };
    const command: GuardedCommand = {
      text: "!once",
      authoritativeCreatedAt: T0,
      withStart: async () => immediate(withdrawn),
    };
    const coordinator = createDeliveryCoordinator({ records: store.open(), now: () => T0 });
    const stopped = await coordinator.deliver({
      binding: BINDING,
      identity: PERSON,
      command,
      effect: () => {
        launches += 1;
        return immediate(answer);
      },
    }).effect;
    expect(stopped).toEqual(withdrawn);
    expect(launches).toBe(0);
    expect(found(await store.open().read(BINDING)).commands.size).toBe(0);
    const next = await coordinator.deliver({
      binding: BINDING,
      identity: {
        ...PERSON,
        eventId: "retry-after-stop",
        person: { ...PERSON.person, attempt: 2 },
      },
      command: { text: "!once", authoritativeCreatedAt: T0 },
      effect: () => {
        launches += 1;
        return immediate(answer);
      },
    }).effect;
    expect(next).toEqual(answer);
    expect(launches).toBe(1);
  });

  test("Stop during reservation save retains started evidence without spawning and later only recovers", async () => {
    const store = deterministicStore(false);
    await store.open().append(BINDING, [initialization]);
    store.setOutage("append");
    const retry = retryGate();
    let stopped = false;
    let launches = 0;
    let recovered = 0;
    const withdrawn: ConfirmedOutcome = {
      kind: "withdrawn",
      shown: false,
      reason: "Stop during save",
    };
    const command: GuardedCommand = {
      text: "!once",
      authoritativeCreatedAt: T0,
      async withStart(reserve, start) {
        await reserve();
        return stopped ? immediate(withdrawn) : start();
      },
    };
    const coordinator = createDeliveryCoordinator({
      records: store.open(),
      now: () => T0,
      awaitRetry: retry.awaitRetry,
    });
    const work = coordinator.deliver({
      binding: BINDING,
      identity: PERSON,
      command,
      effect: () => {
        launches += 1;
        return immediate(answer);
      },
    });
    await retry.blocked;
    stopped = true;
    store.setOutage();
    retry.release();
    expect(await work.effect).toEqual(withdrawn);
    expect(launches).toBe(0);
    expect([...found(await store.open().read(BINDING)).commands.values()][0]?.state).toBe(
      "started"
    );
    const notKnown: ConfirmedOutcome = {
      kind: "answered-command",
      shown: false,
      answer: { ...ANSWER, commandOutcome: "not-known" },
    };
    const next = await createDeliveryCoordinator({ records: store.open(), now: () => T0 }).deliver({
      binding: BINDING,
      identity: {
        ...PERSON,
        eventId: "retry-after-held-save",
        person: { ...PERSON.person, attempt: 2 },
      },
      command: { text: "!once", authoritativeCreatedAt: T0 },
      effect: () => {
        launches += 1;
        return immediate(answer);
      },
      recoverCommand: () => {
        recovered += 1;
        return immediate(notKnown);
      },
    }).effect;
    expect(next).toEqual(notKnown);
    expect(launches).toBe(0);
    expect(recovered).toBe(1);
  });

  test("original binding invalidation while awaiting host guard spawns and acknowledges nothing", async () => {
    const store = deterministicStore(false);
    await store.open().append(BINDING, [initialization]);
    const entered = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const abort = new AbortController();
    let launches = 0;
    const command: GuardedCommand = {
      text: "!once",
      authoritativeCreatedAt: T0,
      async withStart(reserve, start) {
        entered.resolve();
        await release.promise;
        abort.signal.throwIfAborted();
        await reserve();
        abort.signal.throwIfAborted();
        return start();
      },
    };
    const work = createDeliveryCoordinator({ records: store.open(), now: () => T0 }).deliver({
      binding: BINDING,
      identity: PERSON,
      signal: abort.signal,
      command,
      effect: () => {
        launches += 1;
        entered.resolve();
        return immediate(answer);
      },
    });
    await entered.promise;
    abort.abort();
    release.resolve();
    await expect(work.effect).rejects.toMatchObject({ name: "AbortError" });
    await expect(work.admitted).rejects.toMatchObject({ name: "AbortError" });
    expect(launches).toBe(0);
    expect(found(await store.open().read(BINDING)).commands.size).toBe(0);
  });

  test("host guarded start confirms reservation before exactly one synchronous launch", async () => {
    const store = deterministicStore(false);
    await store.open().append(BINDING, [initialization]);
    const order: string[] = [];
    const records = store.open();
    const observed: ConfirmedHostRecords = {
      ...records,
      async append(binding, batch) {
        const result = await records.append(binding, batch);
        if (
          result.kind === "committed" &&
          batch.some((record) => record.kind === "command-state")
        ) {
          order.push("reserved");
        }
        return result;
      },
    };
    const command: GuardedCommand = {
      text: "!once",
      authoritativeCreatedAt: T0,
      async withStart(reserve, start) {
        order.push("guard");
        await reserve();
        const view = found(await records.read(BINDING));
        expect([...view.commands.values()][0]?.state).toBe("started");
        expect(start()).toBe(start());
        return start();
      },
    };
    const outcome = await createDeliveryCoordinator({ records: observed, now: () => T0 }).deliver({
      binding: BINDING,
      identity: PERSON,
      command,
      effect: () => {
        order.push("spawn");
        return immediate(answer);
      },
    }).effect;
    expect(outcome).toEqual(answer);
    expect(order).toEqual(["guard", "reserved", "spawn"]);
  });
});

test("rejects a host start callback before confirmed reservation without spawning", async () => {
  const store = deterministicStore(false);
  await store.open().append(BINDING, [initialization]);
  let launches = 0;
  const command: GuardedCommand = {
    text: "!once",
    authoritativeCreatedAt: T0,
    withStart: async (_reserve, start) => start(),
  };
  const work = createDeliveryCoordinator({ records: store.open(), now: () => T0 }).deliver({
    binding: BINDING,
    identity: PERSON,
    command,
    effect: () => {
      launches += 1;
      return immediate(answer);
    },
  });
  await expect(work.effect).rejects.toThrow("Command start requires a confirmed reservation");
  expect(launches).toBe(0);
  expect(found(await store.open().read(BINDING)).commands.size).toBe(0);
});
