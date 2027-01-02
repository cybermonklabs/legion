import { describe, expect, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import { decideDelivery, type HandledIdentity } from "./identity";
import { createDeliveryCoordinator } from "./record-delivery";
import type { ConfirmedOutcome, DeliveryWork, UnconfirmedOutcome } from "./records";
import {
  ANSWER,
  BINDING,
  completion,
  deterministicStore,
  EFFECT,
  found,
  HOUR,
  immediate,
  observeSettlement,
  PERSON,
  retryGate,
  T0,
} from "./records-test-fixtures";

const shown: ConfirmedOutcome = {
  kind: "conversation",
  shown: true,
  effect: { ...EFFECT, seenAt: T0 },
};
const OTHER = { sessionId: BINDING.sessionId, source: "github", eventId: "event-z" };
const RETRY = { ...PERSON, eventId: "event-b", person: { ...PERSON.person, attempt: 2 } };

describe("two messages under way", () => {
  test.each([
    ["a later message", "admission", OTHER, ["first", "second"]],
    ["a Retry", "outcome", RETRY, ["first"]],
  ] as const)("%s waits for the first one's %s", async (_name, awaited, next, order) => {
    const coordinator = createDeliveryCoordinator({
      records: deterministicStore(false).open(),
      now: () => T0,
    });
    const admission = Promise.withResolvers<void>();
    const outcome = Promise.withResolvers<ConfirmedOutcome>();
    const effects: string[] = [];
    const first = coordinator.deliver({
      binding: BINDING,
      identity: PERSON,
      effect: () => {
        effects.push("first");
        return { admitted: admission.promise, effect: outcome.promise };
      },
    });
    const second = coordinator.deliver({
      binding: BINDING,
      identity: next,
      effect: () => {
        effects.push("second");
        return immediate(shown);
      },
    });
    if (awaited === "outcome") admission.resolve();
    await turn();
    expect(effects).toEqual(["first"]);
    admission.resolve();
    outcome.resolve(shown);
    await Promise.all([first.effect, second.effect]);
    expect(effects).toEqual([...order]);
  });

  test("a cancelled message in the line lets no later one pass the first", async () => {
    const coordinator = createDeliveryCoordinator({
      records: deterministicStore(false).open(),
      now: () => T0,
    });
    const admission = Promise.withResolvers<void>();
    const stop = new AbortController();
    const effects: string[] = [];
    const deliver = (eventId: string, admitted: Promise<void>, signal?: AbortSignal) =>
      coordinator.deliver({
        binding: BINDING,
        identity: { ...OTHER, eventId },
        ...(signal === undefined ? {} : { signal }),
        effect: () => {
          effects.push(eventId);
          return { admitted, effect: Promise.resolve(shown) };
        },
      }).effect;

    const first = deliver("first", admission.promise);
    const cancelled = deliver("cancelled", Promise.resolve(), stop.signal);
    await turn();
    stop.abort(new Error("the relay closed"));
    await expect(cancelled).rejects.toThrow();
    const later = [deliver("second", Promise.resolve()), deliver("third", Promise.resolve())];
    await turn();
    expect(effects).toEqual(["first"]);

    admission.resolve();
    await Promise.all([first, ...later]);
    expect(effects).toEqual(["first", "second", "third"]);
  });

  test("a Retry of a message whose own row is not there does not stop the next one", async () => {
    const retry = retryGate();
    const coordinator = createDeliveryCoordinator({
      records: { ...deterministicStore().open(), confirmRow: async () => ({ kind: "absent" }) },
      now: () => T0,
      awaitRetry: retry.awaitRetry,
    });
    const deliver = (identity: typeof PERSON | typeof RETRY | typeof OTHER) =>
      observeSettlement(
        coordinator.deliver({ binding: BINDING, identity, effect: () => immediate(shown) }).effect
      );
    const odd = deliver(PERSON);
    await retry.blocked;
    const again = deliver(RETRY);
    const next = deliver(OTHER);
    await turn();
    expect({ odd: odd(), again: again(), next: next() }).toEqual({
      odd: false,
      again: false,
      next: true,
    });
  });

  const inOneLine = () => {
    const coordinator = createDeliveryCoordinator({
      records: deterministicStore(false).open(),
      now: () => T0,
    });
    const shows: string[] = [];
    const deliver = (
      name: string,
      identity: HandledIdentity,
      work: () => DeliveryWork<ConfirmedOutcome> = () => immediate(shown)
    ) =>
      coordinator.deliver({
        binding: BINDING,
        identity,
        effect: () => {
          shows.push(name);
          return work();
        },
      }).effect;
    return { deliver, shows };
  };

  test("the messages behind a Retry show in order while the first attempt's answer is open", async () => {
    const { deliver, shows } = inOneLine();
    const answer = Promise.withResolvers<ConfirmedOutcome>();
    const handled = [
      deliver("question", PERSON, () => ({ admitted: Promise.resolve(), effect: answer.promise })),
      deliver("Retry", RETRY),
      ...["a", "b", "c"].map((eventId) => deliver(eventId, { ...OTHER, eventId })),
    ];
    await turn();
    expect(shows).toEqual(["question", "a", "b", "c"]);
    answer.resolve(shown);
    await Promise.all(handled);
    expect(shows).toEqual(["question", "a", "b", "c"]);
  });

  test("of two Retries behind a message that nobody saw, only the first shows", async () => {
    const { deliver, shows } = inOneLine();
    const outcome = Promise.withResolvers<ConfirmedOutcome>();
    const handled = [
      deliver("first", PERSON, () => ({ admitted: Promise.resolve(), effect: outcome.promise })),
      ...[2, 3].map((attempt) =>
        deliver(`attempt ${attempt}`, {
          ...PERSON,
          eventId: `event-${attempt}`,
          person: { ...PERSON.person, attempt },
        })
      ),
    ];
    await turn();
    outcome.resolve({ kind: "failed", shown: false, reason: "nobody saw it" });
    await Promise.all(handled);
    expect(shows).toEqual(["first", "attempt 2"]);
  });
});

describe("confirmed relay records", () => {
  test("reopens after effect before handled append and suppresses only a confirmed row", async () => {
    const store = deterministicStore();
    const [seeded] = store.rows;
    if (seeded === undefined) throw new Error("Expected seeded row");
    seeded.confirmed = false;
    const retry = retryGate();
    const coordinator = createDeliveryCoordinator({
      records: store.open(),
      now: () => T0,
      awaitRetry: retry.awaitRetry,
    });
    let repeatedCards = 0;
    const work = coordinator.deliver({
      binding: BINDING,
      identity: PERSON,
      effect: () => {
        repeatedCards += 1;
        return immediate(shown);
      },
    });
    const settled = observeSettlement(work.effect);
    const admitted = observeSettlement(work.admitted);
    expect(await retry.blocked).toBe("row not saved");
    expect(repeatedCards).toBe(0);
    expect(settled()).toBe(false);
    expect(admitted()).toBe(false);
    expect(await store.open().read(BINDING)).toEqual({ kind: "absent" });
    seeded.confirmed = true;
    retry.release();
    expect(await work.effect).toEqual(shown);
    expect(repeatedCards).toBe(0);
    expect(store.calls.indexOf("confirmRow")).toBeLessThan(store.calls.lastIndexOf("append"));
    const reopened = found(await store.open().read(BINDING));
    expect(decideDelivery(reopened, PERSON, undefined, T0).kind).toBe("handled");
    expect(reopened.completions).toHaveLength(1);
    expect(reopened.completions[0]).toMatchObject({
      identity: {
        person: {
          id: "019c0000-0000-7000-8000-000000000002",
          target: "session:recipient-a",
          edited_at: "2026-12-27T11:59:00Z",
          mode: "aside",
          attempt: 1,
        },
      },
      outcome: { kind: "conversation", shown: true },
    });
  });

  for (const operation of ["read", "findRow", "confirmRow", "append"] as const) {
    test(`holds admission and completion during ${operation} outage without running a duplicate effect`, async () => {
      const store = deterministicStore();
      store.setOutage(operation);
      const retry = retryGate();
      let effects = 0;
      const coordinator = createDeliveryCoordinator({
        records: store.open(),
        now: () => T0,
        awaitRetry: retry.awaitRetry,
      });
      const work = coordinator.deliver({
        binding: BINDING,
        identity: PERSON,
        effect: () => {
          effects += 1;
          return immediate(shown);
        },
      });
      const settled = observeSettlement(work.effect);
      const admitted = observeSettlement(work.admitted);
      await retry.blocked;
      expect(effects).toBe(0);
      expect(settled()).toBe(false);
      expect(admitted()).toBe(false);
      expect(store.raw).toEqual([]);
      store.setOutage();
      retry.release();
      expect(await work.effect).toEqual(shown);
      expect(effects).toBe(0);
      expect(found(await store.open().read(BINDING)).completions).toHaveLength(1);
    });
  }

  test("tells its completed hook of a delivery only once the delivery's completion is saved", async () => {
    const store = deterministicStore(false);
    store.setOutage("append");
    const retry = retryGate();
    const told: unknown[] = [];
    const coordinator = createDeliveryCoordinator({
      records: store.open(),
      now: () => T0,
      awaitRetry: retry.awaitRetry,
      completed: (identity, outcome) => told.push({ identity, outcome, saved: store.raw.length }),
    });
    const work = coordinator.deliver({
      binding: BINDING,
      identity: PERSON,
      effect: () => immediate(shown),
    });
    await retry.blocked;
    expect(told).toEqual([]);
    store.setOutage();
    retry.release();
    await work.effect;
    expect(told).toEqual([{ identity: PERSON, outcome: shown, saved: 1 }]);
  });

  test("unconfirmed append changes no durable decision and resumes without repeating its effect", async () => {
    const store = deterministicStore(false);
    store.setOutage("append");
    const retry = retryGate();
    let effects = 0;
    const coordinator = createDeliveryCoordinator({
      records: store.open(),
      now: () => T0,
      awaitRetry: retry.awaitRetry,
    });
    const work = coordinator.deliver({
      binding: BINDING,
      identity: PERSON,
      effect: () => {
        effects += 1;
        return immediate(shown);
      },
    });
    const settled = observeSettlement(work.effect);
    await work.admitted;
    await retry.blocked;
    expect(settled()).toBe(false);
    expect(await store.open().read(BINDING)).toEqual({ kind: "absent" });
    expect(effects).toBe(1);
    store.setOutage();
    retry.release();
    await work.effect;
    expect(effects).toBe(1);
    expect(
      decideDelivery(found(await store.open().read(BINDING)), PERSON, undefined, T0).kind
    ).toBe("handled");
  });

  test("two sequences sharing an identity join one live completion and a failed first effect permits retry", async () => {
    const store = deterministicStore(false);
    const coordinator = createDeliveryCoordinator({ records: store.open(), now: () => T0 });
    const effect = Promise.withResolvers<ConfirmedOutcome>();
    let effects = 0;
    const request = {
      binding: BINDING,
      identity: PERSON,
      effect: () => {
        effects += 1;
        return { admitted: Promise.resolve(), effect: effect.promise };
      },
    };
    const first = coordinator.deliver(request);
    const joined = coordinator.deliver({
      ...request,
      identity: { ...PERSON, eventId: "same-attempt-second-event" },
    });
    await first.admitted;
    expect(effects).toBe(1);
    effect.reject(new Error("first effect failed"));
    await expect(first.effect).rejects.toThrow("first effect failed");
    await expect(joined.effect).rejects.toThrow("first effect failed");
    expect(await store.open().read(BINDING)).toEqual({ kind: "absent" });
    await coordinator.deliver({
      ...request,
      effect: () => {
        effects += 1;
        return immediate(shown);
      },
    }).effect;
    expect(effects).toBe(2);
  });

  test("admits a burst in order before an earlier completion is known", async () => {
    const store = deterministicStore(false);
    const firstAdmitted = Promise.withResolvers<void>();
    const firstEffect = Promise.withResolvers<ConfirmedOutcome>();
    const coordinator = createDeliveryCoordinator({ records: store.open(), now: () => T0 });
    const entered: string[] = [];
    const first = coordinator.deliver({
      binding: BINDING,
      identity: PERSON,
      effect: () => {
        entered.push("first");
        return { admitted: firstAdmitted.promise, effect: firstEffect.promise };
      },
    });
    const next = coordinator.deliver({
      binding: BINDING,
      identity: { sessionId: BINDING.sessionId, source: "dispatch", eventId: "unrelated" },
      effect: () => {
        entered.push("next");
        return immediate(shown);
      },
    });
    const nextSettled = observeSettlement(next.admitted);
    await Promise.resolve();
    expect(nextSettled()).toBe(false);
    firstAdmitted.resolve();
    await next.admitted;
    await next.effect;
    expect(entered).toEqual(["first", "next"]);
    expect(
      found(await store.open().read(BINDING)).completions.every(
        (entry) => entry.identity.eventId !== PERSON.eventId
      )
    ).toBe(true);
    firstEffect.resolve(shown);
    await Promise.all([first.effect, next.effect]);
  });

  test("invalidates the original binding during lookup without admitting or recording", async () => {
    const store = deterministicStore();
    store.setOutage("findRow");
    const retry = retryGate();
    const abort = new AbortController();
    let effects = 0;
    const coordinator = createDeliveryCoordinator({
      records: store.open(),
      awaitRetry: retry.awaitRetry,
    });
    const work = coordinator.deliver({
      binding: BINDING,
      identity: PERSON,
      signal: abort.signal,
      effect: () => {
        effects += 1;
        return immediate(shown);
      },
    });
    await retry.blocked;
    abort.abort();
    await expect(work.effect).rejects.toMatchObject({ name: "AbortError" });
    await expect(work.admitted).rejects.toMatchObject({ name: "AbortError" });
    expect(effects).toBe(0);
    expect(store.raw).toEqual([]);
    retry.release();
  });

  test("shows no second message while the save of the first fails", async () => {
    const store = deterministicStore(false);
    store.setOutage("append");
    const retry = retryGate();
    const coordinator = createDeliveryCoordinator({
      records: store.open(),
      now: () => T0,
      awaitRetry: retry.awaitRetry,
    });
    let seconds = 0;
    const first = coordinator.deliver({
      binding: BINDING,
      identity: PERSON,
      effect: () => immediate(shown),
    });
    await retry.blocked;
    const next = coordinator.deliver({
      binding: BINDING,
      identity: OTHER,
      effect: () => {
        seconds += 1;
        return immediate(shown);
      },
    });
    await turn();
    expect(seconds).toBe(0);
    store.setOutage();
    retry.release();
    await Promise.all([first.effect, next.effect]);
    expect(seconds).toBe(1);
  });

  test.each([
    ["is not there", { kind: "absent" }],
    [
      "is another one",
      {
        kind: "found",
        value: {
          ...EFFECT,
          row: { ...EFFECT.row, location: { kind: "entry", entryId: "other", ordinal: 99 } },
        },
      },
    ],
  ] as const)("a message whose own row %s does not stop the next one", async (_row, answer) => {
    const retry = retryGate();
    const coordinator = createDeliveryCoordinator({
      records: { ...deterministicStore().open(), confirmRow: async () => answer },
      now: () => T0,
      awaitRetry: retry.awaitRetry,
    });
    const odd = coordinator.deliver({
      binding: BINDING,
      identity: PERSON,
      effect: () => immediate(shown),
    });
    const oddSettled = observeSettlement(odd.effect);
    await retry.blocked;
    const next = coordinator.deliver({
      binding: BINDING,
      identity: OTHER,
      effect: () => immediate(shown),
    });
    const nextSettled = observeSettlement(next.effect);
    await turn();
    expect({ odd: oddSettled(), next: nextSettled() }).toEqual({ odd: false, next: true });
  });

  test("retains late side question and terminal no display outcomes across restart", async () => {
    for (const outcome of [
      { kind: "passed-over", shown: false, reason: "late side question" },
      { kind: "refused", shown: false, reason: "refused" },
      { kind: "withdrawn", shown: false, reason: "withdrawn" },
      { kind: "failed", shown: false, reason: "terminal failure" },
      { kind: "answered-side-question", shown: true, answer: ANSWER },
      { kind: "answered-command", shown: false, answer: ANSWER },
    ] satisfies ConfirmedOutcome[]) {
      const store = deterministicStore(false);
      const first = createDeliveryCoordinator({ records: store.open(), now: () => T0 });
      await first.deliver({ binding: BINDING, identity: PERSON, effect: () => immediate(outcome) })
        .effect;
      const restarted = createDeliveryCoordinator({
        records: store.open(),
        now: () => T0 + 100 * HOUR,
      });
      let effects = 0;
      const result = await restarted.deliver({
        binding: BINDING,
        identity: PERSON,
        effect: () => {
          effects += 1;
          return immediate(shown);
        },
      }).effect;
      expect(result).toEqual(outcome);
      expect(effects).toBe(0);
      expect(found(await store.open().read(BINDING)).completions[0]?.shown).toBe(outcome.shown);
      expect(store.rows).toEqual([]);
    }
  });

  test("fixed unconfirmed startup writes and suppresses ordinary restart without fabricating receipts", async () => {
    const store = deterministicStore(false);
    const unconfirmed: UnconfirmedOutcome = {
      kind: "conversation",
      shown: true,
      row: EFFECT.row,
      writtenAt: T0,
    };
    await createDeliveryCoordinator({ records: store.openUnconfirmed(), now: () => T0 }).deliver({
      binding: BINDING,
      identity: PERSON,
      effect: () => immediate(unconfirmed),
    }).effect;
    let effects = 0;
    const outcome = await createDeliveryCoordinator({
      records: store.openUnconfirmed(),
      now: () => T0,
    }).deliver({
      binding: BINDING,
      identity: PERSON,
      effect: () => {
        effects += 1;
        return immediate(unconfirmed);
      },
    }).effect;
    expect(outcome).toEqual(unconfirmed);
    expect(effects).toBe(0);
    expect(store.calls).not.toContain("confirmRow");
    expect(found(await store.open().read(BINDING)).completions[0]?.confirmation).toBe(
      "unconfirmed-host"
    );
    expect("receipt" in outcome).toBe(false);
  });
});

describe("recorded effect reference recovery", () => {
  test("relooks up a saved completion after replacement incarnation and confirms the current exact row", async () => {
    const store = deterministicStore();
    await store.open().append(BINDING, [completion(PERSON, shown)]);
    const current = {
      ...EFFECT.row,
      journal: { ...EFFECT.row.journal, incarnation: "replacement-incarnation" },
    };
    const [seeded] = store.rows;
    if (seeded === undefined) throw new Error("Expected seeded row");
    seeded.row = current;
    let effects = 0;
    const work = createDeliveryCoordinator({ records: store.open(), now: () => T0 }).deliver({
      binding: BINDING,
      identity: PERSON,
      effect: () => {
        effects += 1;
        return immediate(shown);
      },
    });
    expect(await work.effect).toMatchObject({ kind: "conversation", effect: { row: current } });
    expect(effects).toBe(0);
  });
});

test("keeps committed completion authoritative after successful whole history row absence", async () => {
  const store = deterministicStore(false);
  await store.open().append(BINDING, [completion(PERSON, shown)]);
  let effects = 0;
  const work = createDeliveryCoordinator({ records: store.open(), now: () => T0 }).deliver({
    binding: BINDING,
    identity: PERSON,
    effect: () => {
      effects += 1;
      return immediate(shown);
    },
  });
  expect(await work.effect).toEqual(shown);
  expect(effects).toBe(0);
});

test("the coordinator names each of its questions for a delivery as one to the records or one about the rows", async () => {
  const records = deterministicStore(false).open();
  const asked: string[] = [];
  const spied = new Proxy(records, {
    get(target, key, receiver) {
      const value = Reflect.get(target, key, receiver);
      if (typeof value !== "function") return value;
      return (...args: unknown[]) => {
        asked.push(String(key));
        return value.apply(target, args);
      };
    },
  });
  const work = createDeliveryCoordinator({ records: spied, now: () => T0 }).deliver({
    binding: BINDING,
    identity: PERSON,
    effect: () => immediate(shown),
    waitsForRecords: (asks) => {
      asked.push(asks);
      return () => undefined;
    },
  });
  expect(await work.effect).toEqual(shown);
  const named = asked.flatMap((kind, index) =>
    kind === "records" || kind === "rows" ? [`${kind} ${asked[index + 1]}`] : []
  );
  expect([...new Set(named)].sort()).toEqual(["records append", "records read", "rows findRepeat"]);
});
