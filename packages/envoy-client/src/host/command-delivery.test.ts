import { describe, expect, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import type { HandledIdentity, PersonIdentity } from "./identity";
import {
  type BeginCommand,
  type CommandStarters,
  createDeliveryCoordinator,
  type DeliveryRequest,
  StartRefusedError,
} from "./record-delivery";
import type {
  CommandPayload,
  CommandProcess,
  ConfirmedHostRecords,
  ConfirmedOutcome,
  HostRecord,
} from "./records";
import {
  ANSWER,
  BINDING,
  completion,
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

  test("a kill after a Stop during the reservation save retains started evidence, and a Retry only recovers", async () => {
    const store = deterministicStore(false);
    await store.open().append(BINDING, [initialization]);
    store.setOutage("append");
    const retry = retryGate();
    let stopped = false;
    let launches = 0;
    let recovered = 0;
    const untilStopped = Promise.withResolvers<void>();
    const killed = Promise.withResolvers<ConfirmedOutcome>();
    const command: GuardedCommand = {
      text: "!once",
      authoritativeCreatedAt: T0,
      async withStart(reserve, start) {
        await reserve();
        if (!stopped) return start();
        untilStopped.resolve();
        return { admitted: Promise.resolve(), effect: killed.promise };
      },
    };
    const coordinator = createDeliveryCoordinator({
      records: store.open(),
      now: () => T0,
      awaitRetry: retry.awaitRetry,
    });
    coordinator.deliver({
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
    await untilStopped.promise;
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
      async appendIf(...start) {
        const result = await records.appendIf(...start);
        if (result.kind === "committed") order.push("reserved");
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

describe("a command is decided where it starts", () => {
  const { person } = PERSON;
  const correctedAt = "2026-12-27T12:01:00Z";
  const OTHER_COPIES = [
    { other: "with corrected words", person: { ...person, edited_at: correctedAt } },
    { other: "for another recipient", person: { ...person, target: "session:recipient-b" } },
    { other: "in another mode", person: { ...person, mode: "steer", edited_at: correctedAt } },
    {
      other: "of a later attempt, which Dispatch never accepts,",
      person: { ...person, attempt: 2, edited_at: correctedAt },
    },
  ] as const;
  const copyOf = (copy: PersonIdentity): HandledIdentity => ({
    ...PERSON,
    eventId: "copy",
    dedupeKey: "dispatch:comment:copy",
    person: copy,
  });

  async function opened(savingStart: () => Promise<void> = () => Promise.resolve()) {
    const store = deterministicStore(false);
    const records = store.open();
    await records.append(BINDING, [initialization]);
    const retry = retryGate();
    const coordinator = createDeliveryCoordinator({
      records: {
        ...records,
        async appendIf(binding, batch, may) {
          const isFree = may(found(await records.read(binding)));
          await savingStart();
          return await records.appendIf(binding, batch, () => isFree);
        },
      },
      now: () => T0,
      awaitRetry: retry.awaitRetry,
    });
    const states = async () =>
      [...found(await store.open().read(BINDING)).commands.values()].map(({ state }) => state);
    const waiting = (identity: HandledIdentity, isKnownCommand = true) => {
      const cleared = Promise.withResolvers<BeginCommand>();
      const ended = Promise.withResolvers<ConfirmedOutcome>();
      const handOver = (begin: BeginCommand) => {
        cleared.resolve(begin);
        return { admitted: Promise.resolve(), effect: ended.promise };
      };
      const work = coordinator.deliver({
        binding: BINDING,
        identity,
        effect: handOver,
        ...(isKnownCommand && {
          command: {
            text: "!once",
            authoritativeCreatedAt: T0,
            withStart: async (reserve: () => Promise<void>) => handOver(reserve),
          },
        }),
      });
      const start = async (): Promise<string> => {
        const begin = await cleared.promise;
        return await begin("!once").then(
          () => "runs",
          (error: unknown) => {
            if (!(error instanceof StartRefusedError)) throw error;
            return error.isTakenBack ? "taken back" : "has started";
          }
        );
      };
      const end = async (outcome: ConfirmedOutcome): Promise<void> => {
        ended.resolve(outcome);
        await work.effect;
      };
      const giveBack = async (): Promise<void> => {
        ended.reject(new Error("the Stop failed"));
        await work.effect.catch(() => undefined);
        for (let step = 0; step < 5; step += 1) await turn();
      };
      return { cleared: cleared.promise, end, giveBack, start, work };
    };
    return { coordinator, retry, states, store, waiting };
  }

  test.each(
    OTHER_COPIES.flatMap((copy) => [
      { ...copy, isKnownCommand: true, found: "known as a command at once" },
      { ...copy, isKnownCommand: false, found: "found to be a command late" },
    ])
  )(
    "a copy $other, $found and cleared beside the first one, does not run",
    async ({ person: copy, isKnownCommand }) => {
      const { states, waiting } = await opened();
      const first = waiting(PERSON);
      const second = waiting(copyOf(copy), isKnownCommand);
      await Promise.all([first.cleared, second.cleared]);
      expect(await Promise.all([first.start(), second.start()])).toEqual(["runs", "has started"]);
      expect(await states()).toEqual(["started"]);
    }
  );

  test.each(OTHER_COPIES)(
    "a copy $other that comes after a kill is recovered and does not run",
    async ({ person: copy }) => {
      const { store, waiting } = await opened();
      expect(await waiting(PERSON).start()).toBe("runs");
      let launches = 0;
      const recovered: CommandPayload["state"][] = [];
      await createDeliveryCoordinator({ records: store.open(), now: () => T0 }).deliver({
        binding: BINDING,
        identity: copyOf(copy),
        command: { text: "!once", authoritativeCreatedAt: T0 },
        effect: () => {
          launches += 1;
          return immediate(answer);
        },
        recoverCommand: ({ state }) => {
          recovered.push(state);
          return immediate(answer);
        },
      }).effect;
      expect({ launches, recovered }).toEqual({ launches: 0, recovered: ["result-not-known"] });
    }
  );

  test("a process that read the records before another one started the command does not run it", async () => {
    const { store, waiting } = await opened();
    const records = store.open();
    const before = await records.read(BINDING);
    expect(await waiting(PERSON).start()).toBe("runs");
    let launches = 0;
    let recoveries = 0;
    await createDeliveryCoordinator({
      records: { ...records, read: async () => before },
      now: () => T0,
    }).deliver({
      binding: BINDING,
      identity: PERSON,
      command: { text: "!once", authoritativeCreatedAt: T0 },
      effect: () => {
        launches += 1;
        return immediate(answer);
      },
      recoverCommand: () => {
        recoveries += 1;
        return immediate(answer);
      },
    }).effect;
    expect({ launches, recoveries }).toEqual({ launches: 0, recoveries: 1 });
    expect(store.raw.filter((row) => row.includes('"state":"started"'))).toHaveLength(1);
  });

  test("a Retry with a key of its own whose start is refused reads the records once more, and then is recovered", async () => {
    const { store, waiting } = await opened();
    const records = store.open();
    expect(await waiting(PERSON).start()).toBe("runs");
    const retry = copyOf({ ...person, attempt: 2 });
    const seen = { launches: 0, reads: 0, recoveries: 0 };
    await createDeliveryCoordinator({
      records: {
        ...records,
        async read(binding) {
          seen.reads += 1;
          if (seen.reads === 3) await records.append(BINDING, [completion(retry, answer)]);
          return await records.read(binding);
        },
      },
      now: () => T0,
    }).deliver({
      binding: BINDING,
      identity: retry,
      command: { text: "!once", authoritativeCreatedAt: T0 },
      effect: () => {
        seen.launches += 1;
        return immediate(answer);
      },
      recoverCommand: () => {
        seen.recoveries += 1;
        return immediate(answer);
      },
    }).effect;
    expect(seen).toEqual({ launches: 0, reads: 2, recoveries: 1 });
  });

  test("a copy that the coordinator starts itself is recovered where another one starts first", async () => {
    const { coordinator, waiting } = await opened();
    const first = waiting(PERSON);
    const begin = await first.cleared;
    let launches = 0;
    let recoveries = 0;
    const second = coordinator.deliver({
      binding: BINDING,
      identity: copyOf(OTHER_COPIES[0].person),
      command: {
        text: "!once",
        authoritativeCreatedAt: T0,
        withStart: async (reserve, start) => {
          await begin("!once");
          await reserve();
          return start();
        },
      },
      effect: () => {
        launches += 1;
        return immediate(answer);
      },
      recoverCommand: () => {
        recoveries += 1;
        return immediate(answer);
      },
    });
    expect(await second.effect).toEqual(answer);
    expect({ launches, recoveries }).toEqual({ launches: 0, recoveries: 1 });
  });

  test("a Stop takes back a command that waits, nothing of it is saved, and its Retry runs", async () => {
    const { coordinator, states, waiting } = await opened();
    const first = waiting(PERSON);
    await first.cleared;
    expect(coordinator.takeBack(first.work)).toBe(true);
    expect(await first.start()).toBe("taken back");
    expect(await states()).toEqual([]);
    await first.end({ kind: "withdrawn", shown: false, reason: "a Stop took it back" });
    expect(await waiting(copyOf({ ...person, attempt: 2 })).start()).toBe("runs");
  });

  const WITHDRAWN = { kind: "withdrawn", shown: false, reason: "a Stop took it back" } as const;
  const SAME_ATTEMPT = OTHER_COPIES.filter(({ person: copy }) => copy.attempt === person.attempt);
  test.each(
    SAME_ATTEMPT.flatMap((copy) => [
      { ...copy, isSaved: false, when: "before the Stop's end is saved" },
      { ...copy, isSaved: true, when: "after the Stop's end is saved" },
    ])
  )(
    "a copy $other does not run $when, where the Stop took back the first one",
    async ({ person: copy, isSaved }) => {
      const { coordinator, states, waiting } = await opened();
      const [first, second] = [waiting(PERSON), waiting(copyOf(copy))];
      await Promise.all([first.cleared, second.cleared]);
      expect(coordinator.takeBack(first.work)).toBe(true);
      if (isSaved) await first.end(WITHDRAWN);
      expect(await second.start()).toBe("taken back");
      expect(await states()).toEqual([]);
    }
  );

  test("a copy runs where the Stop failed and gave the first one back", async () => {
    const { coordinator, waiting } = await opened();
    const [first, second] = [waiting(PERSON), waiting(copyOf(OTHER_COPIES[0].person))];
    await Promise.all([first.cleared, second.cleared]);
    expect(coordinator.takeBack(first.work)).toBe(true);
    await first.giveBack();
    expect(await second.start()).toBe("runs");
  });

  test("a copy that the coordinator starts itself ends as withdrawn after a Stop", async () => {
    const { coordinator, waiting } = await opened();
    const first = waiting(PERSON);
    await first.cleared;
    expect(coordinator.takeBack(first.work)).toBe(true);
    await first.end(WITHDRAWN);
    let launches = 0;
    const second = await coordinator.deliver({
      binding: BINDING,
      identity: copyOf(OTHER_COPIES[0].person),
      command: { text: "!once", authoritativeCreatedAt: T0 },
      effect: () => {
        launches += 1;
        return immediate(answer);
      },
    }).effect;
    expect({ kind: second.kind, launches }).toEqual({ kind: "withdrawn", launches: 0 });
  });

  test("a Stop takes back a command while its start is being saved", async () => {
    const { coordinator, retry, states, store, waiting } = await opened();
    const { cleared, end, start, work } = waiting(PERSON);
    await cleared;
    store.setOutage("append");
    const started = start();
    await retry.blocked;
    expect(coordinator.takeBack(work)).toBe(true);
    const ended = end({ kind: "withdrawn", shown: false, reason: "a Stop took it back" });
    store.setOutage();
    retry.release();
    expect(await started).toBe("taken back");
    await ended;
    expect(await states()).toEqual([]);
    expect(await waiting(copyOf({ ...person, attempt: 2 })).start()).toBe("runs");
  });

  test("a Stop's end of a command is saved after a start that is still on its way", async () => {
    const saving = Promise.withResolvers<void>();
    const store = Promise.withResolvers<void>();
    const { coordinator, states, waiting } = await opened(async () => {
      saving.resolve();
      await store.promise;
    });
    const { end, start, work } = waiting(PERSON);
    const started = start();
    await saving.promise;
    expect(coordinator.takeBack(work)).toBe(true);
    const ended = end({ kind: "withdrawn", shown: false, reason: "a Stop took it back" });
    for (let step = 0; step < 20; step += 1) await turn();
    store.resolve();
    expect(await started).toBe("taken back");
    await ended;
    expect(await states()).toEqual(["queued"]);
  });

  test("the withdrawal of a Retry takes back no start of an earlier attempt", async () => {
    const { states, store, waiting } = await opened();
    expect(await waiting(PERSON).start()).toBe("runs");
    const retried = { ...PERSON, eventId: "retry", person: { ...person, attempt: 2 } };
    const outcome = { kind: "withdrawn", shown: false, reason: "a Stop took it back" } as const;
    await store.open().append(BINDING, [
      {
        format: 1,
        required: true,
        ...BINDING,
        id: "retry-withdrawn",
        recordedAt: T0,
        kind: "completion",
        payload: { identity: retried, confirmation: "confirmed", outcome },
      },
    ]);
    expect(await states()).toEqual(["started"]);
  });

  test("a Stop takes back a message that the records still hold up", async () => {
    const { coordinator, retry, store, waiting } = await opened();
    store.setOutage("read");
    const { start, work } = waiting(PERSON);
    await retry.blocked;
    expect(coordinator.takeBack(work)).toBe(true);
    store.setOutage();
    retry.release();
    expect(await start()).toBe("taken back");
  });

  test("a Stop does not take back a copy that is recovered, since the command may have run", async () => {
    const { store, waiting } = await opened();
    expect(await waiting(PERSON).start()).toBe("runs");
    const asked = Promise.withResolvers<void>();
    const told = Promise.withResolvers<ConfirmedOutcome>();
    const coordinator = createDeliveryCoordinator({ records: store.open(), now: () => T0 });
    const work = coordinator.deliver({
      binding: BINDING,
      identity: copyOf(OTHER_COPIES[1].person),
      command: { text: "!once", authoritativeCreatedAt: T0 },
      effect: () => immediate(answer),
      recoverCommand: () => {
        asked.resolve();
        return { admitted: Promise.resolve(), effect: told.promise };
      },
    });
    await asked.promise;
    expect(coordinator.takeBack(work)).toBe(false);
    told.resolve(answer);
    expect(await work.effect).toEqual(answer);
  });

  test("a Stop does not take back a copy that another process was first to start", async () => {
    const { store, waiting } = await opened();
    const records = store.open();
    const before = await records.read(BINDING);
    expect(await waiting(PERSON).start()).toBe("runs");
    const takenBack: boolean[] = [];
    let stop = (): boolean => true;
    let isFirst = true;
    const coordinator = createDeliveryCoordinator({
      records: {
        ...records,
        async read(binding) {
          if (isFirst) {
            isFirst = false;
            return before;
          }
          takenBack.push(stop());
          return await records.read(binding);
        },
      },
      now: () => T0,
    });
    const work = coordinator.deliver({
      binding: BINDING,
      identity: PERSON,
      command: { text: "!once", authoritativeCreatedAt: T0 },
      effect: () => immediate(answer),
      recoverCommand: () => immediate(answer),
    });
    stop = () => coordinator.takeBack(work);
    expect(await work.effect).toEqual(answer);
    expect(takenBack).toEqual([false]);
  });

  test("a Stop takes back no command whose start is saved, and none twice", async () => {
    const { coordinator, waiting } = await opened();
    const { end, start, work } = waiting(PERSON);
    expect(await start()).toBe("runs");
    expect(coordinator.takeBack(work)).toBe(false);
    await end(answer);
    expect(coordinator.takeBack(work)).toBe(false);
  });
});

describe("a command that another process started", () => {
  const OWN = { pid: 11, started: "own" };
  const OTHER = { pid: 12, started: "other" };
  const NOT_KNOWN: ConfirmedOutcome = { kind: "failed", shown: false, reason: "not known" };
  const atWork = async (): Promise<void> => {
    throw new Error("the other process works on it");
  };
  const isOver = async (): Promise<void> => undefined;

  async function startedBy(process: CommandProcess | undefined) {
    const store = deterministicStore(false);
    const records = store.open();
    await records.append(BINDING, [initialization]);
    const before = await records.read(BINDING);
    const start: HostRecord<"command-state"> = {
      format: 1,
      required: true,
      ...BINDING,
      id: "started-elsewhere",
      recordedAt: T0,
      kind: "command-state",
      payload: { identity: PERSON, command: "!once", state: "started", process },
    };
    await records.append(BINDING, [start]);
    const asked: CommandProcess[] = [];
    const seen = { asked, launches: 0, told: 0 };
    const copy = (refuseAtWork: CommandStarters["refuseAtWork"], readsBefore = false) => {
      let reads = readsBefore ? 1 : 0;
      return createDeliveryCoordinator({
        records: {
          ...records,
          read: async (binding) => (reads-- > 0 ? before : await records.read(binding)),
        },
        now: () => T0,
        starters: {
          own: async () => OWN,
          async refuseAtWork(starter) {
            asked.push(starter);
            await refuseAtWork(starter);
          },
        },
      }).deliver({
        binding: BINDING,
        identity: PERSON,
        command: { text: "!once", authoritativeCreatedAt: T0 },
        effect: () => {
          seen.launches += 1;
          return immediate(answer);
        },
        recoverCommand: () => {
          seen.told += 1;
          return immediate(NOT_KNOWN);
        },
      }).effect;
    };
    return { copy, records, saved: () => store.raw.length, seen };
  }

  test.each([
    ["reads the start", false],
    ["read the records before the start", true],
  ] as const)(
    "a copy that %s ends without an answer while that process works, and is answered once it is gone",
    async (_, readsBefore) => {
      const { copy, saved, seen } = await startedBy(OTHER);
      const before = saved();
      for (let sent = 0; sent < 4; sent += 1) {
        await expect(copy(atWork, readsBefore)).rejects.toThrow("the other process works on it");
      }
      expect({ ...seen, saved: saved() }).toEqual({
        asked: [OTHER, OTHER, OTHER, OTHER],
        launches: 0,
        told: 0,
        saved: before,
      });
      expect(await copy(isOver, readsBefore)).toEqual(NOT_KNOWN);
      expect(await copy(isOver)).toEqual(NOT_KNOWN);
      expect({ launches: seen.launches, told: seen.told }).toEqual({ launches: 0, told: 1 });
    }
  );

  test("a result that is saved just before that process ends is the end of the copy", async () => {
    const { copy, records, seen } = await startedBy(OTHER);
    const endsWithResult = async (): Promise<void> => {
      await records.append(BINDING, [completion(PERSON, answer)]);
    };
    expect(await copy(endsWithResult)).toEqual(answer);
    expect(seen).toEqual({ asked: [OTHER], launches: 0, told: 0 });
  });

  test("a result that is saved after the copy read the records is the end of the copy", async () => {
    const { copy, records, seen } = await startedBy(OTHER);
    await records.append(BINDING, [completion(PERSON, answer)]);
    expect(await copy(atWork, true)).toEqual(answer);
    expect(seen).toEqual({ asked: [], launches: 0, told: 0 });
  });

  test("a start that names no process is answered at once", async () => {
    const { copy, seen } = await startedBy(undefined);
    expect(await copy(atWork)).toEqual(NOT_KNOWN);
    expect(seen).toEqual({ asked: [], launches: 0, told: 1 });
  });

  test.each([
    ["names its process", OWN],
    ["names none where its process cannot be read", undefined],
  ] as const)("a saved start %s", async (_, own) => {
    const store = deterministicStore(false);
    await store.open().append(BINDING, [initialization]);
    await createDeliveryCoordinator({
      records: store.open(),
      now: () => T0,
      starters: { own: async () => own, refuseAtWork: isOver },
    }).deliver({
      binding: BINDING,
      identity: PERSON,
      command: { text: "!once", authoritativeCreatedAt: T0 },
      effect: () => immediate(answer),
    }).effect;
    const started = found(await store.open().read(BINDING)).records.flatMap(({ record }) =>
      record?.kind === "command-state" && record.payload.state === "started"
        ? [record.payload.process]
        : []
    );
    expect(started).toEqual([own]);
  });
});
