import { describe, expect, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import {
  type ConsumerDeliveryHost,
  type ConsumerDeliveryOptions,
  type ConsumerDeliverySnapshot,
  type ConsumerFrame,
  type ConsumerGapNotice,
  createConsumerDelivery,
  deliverSubject,
  gapNoticeText,
  RELAY_PROGRESS_INTERVAL_MS,
} from "../consumer-delivery";
import type { RelayMessage } from "../relay-frame";
import type { DeliveryAnswer, EnvoyGapKey } from "../transport";
import { AGENT, SESSION } from "./consumer-session";

type DurableGap = NonNullable<ConsumerDeliveryHost["durableGap"]>;
type KeyedNotice = Parameters<DurableGap>[0];

const STREAM = "stream-gap";
const FIRST: EnvoyGapKey = { stream_id: STREAM, sequence: 101 };
const SECOND: EnvoyGapKey = { stream_id: STREAM, sequence: 150 };
const LOWER: EnvoyGapKey = { stream_id: STREAM, sequence: 12 };
const AT = Date.parse("2026-12-27T00:00:00Z");

function answer(gap: boolean, key?: EnvoyGapKey): DeliveryAnswer {
  return {
    mode: "consumer",
    subject: deliverSubject(SESSION),
    stream_id: STREAM,
    consumer_start: 200,
    gap,
    ...(key === undefined ? {} : { gap_key: key }),
  };
}

function frame(seq: number, gap: boolean, key?: EnvoyGapKey): RelayMessage {
  const headers: Record<string, string> = {
    "Envoy-Subject": AGENT,
    "Envoy-Stream-Seq": String(seq),
    "Envoy-Stream-Id": STREAM,
    "Envoy-Delivered": "1",
    "Envoy-Stored-At": new Date(AT + 1_000).toISOString(),
    ...(gap ? { "Envoy-Gap": "true" } : {}),
    ...(key === undefined
      ? {}
      : {
          "Envoy-Gap-Stream-Id": key.stream_id,
          "Envoy-Gap-Stream-Seq": String(key.sequence),
        }),
  };
  return {
    data: JSON.stringify({ source: "agent", event_id: `evt-${seq}` }),
    reply: `_INBOX.gap.${seq}`,
    headers: { get: (name) => headers[name] ?? "" },
  };
}

function setup(durableGap?: DurableGap, deliver?: ConsumerDeliveryHost["deliver"]) {
  const told: ConsumerGapNotice[] = [];
  const handed: ConsumerFrame[] = [];
  const logs: string[] = [];
  const persisted: ConsumerDeliverySnapshot[] = [];
  const replies: Array<readonly [string, Parameters<ConsumerDeliveryOptions["publish"]>[1]]> = [];
  const timers = new Set<{ readonly ms: number; readonly run: () => void }>();
  const host: ConsumerDeliveryHost = {
    deliver: (received) => {
      handed.push(received);
      return deliver?.(received);
    },
    gap: (notice) => {
      told.push(notice);
    },
    log: (message) => logs.push(message),
    ...(durableGap === undefined ? {} : { durableGap }),
  };
  const delivery = createConsumerDelivery({
    sessionID: SESSION,
    host,
    ledger: { delivered: () => false, liveFailed: async () => false },
    publish: (reply, body) => replies.push([reply, body]),
    persist: (snapshot) => {
      persisted.push(snapshot);
      return true;
    },
    now: () => AT,
    every: (ms, run) => {
      const timer = { ms, run };
      timers.add(timer);
      return () => timers.delete(timer);
    },
  });
  return {
    delivery,
    told,
    handed,
    logs,
    persisted,
    replies,
    registration: () => delivery.registration(),
    progress: () => {
      for (const timer of timers) if (timer.ms === RELAY_PROGRESS_INTERVAL_MS) timer.run();
    },
  };
}

function recordingHost() {
  const rows: string[] = [];
  const records = new Set<string>();
  const durableGap: DurableGap = async (notice) => {
    const id = `${notice.key.stream_id}:${notice.key.sequence}`;
    if (records.has(id)) return;
    rows.push(gapNoticeText(notice));
    records.add(id);
  };
  return { rows, durableGap };
}

const keys = (notices: readonly KeyedNotice[]) => notices.map((notice) => notice.key);

describe("keyed gaps", () => {
  for (const [scenario, loss, start, expected] of [
    ["same loss", FIRST, 200, 300],
    ["new loss", LOWER, 200, 199],
    ["changed start", FIRST, 150, 149],
    ["no key", undefined, 200, 199],
  ] as const) {
    test(`an interrupted confirmation restores the processed position for the same loss only: ${scenario}`, async () => {
      const { rows, durableGap } = recordingHost();
      const before = setup(durableGap);
      before.registration();
      before.delivery.answered(answer(true, FIRST));
      await turn();
      before.delivery.receive(frame(300, false));
      await turn();
      expect(before.handed).toHaveLength(1);
      before.handed[0]?.done();
      expect(before.registration().confirmed_gap).toEqual(FIRST);
      const saved = before.delivery.snapshot();
      expect(saved.resume).toEqual({ stream_id: STREAM, seq: 300 });
      expect(saved.gap_keys).toBeUndefined();
      before.delivery.close();

      const after = setup(durableGap);
      after.delivery.restore(saved);
      const initial = after.registration();
      expect(initial.resume).toEqual({ stream_id: STREAM, seq: 300 });
      expect(initial.confirmed_gap).toBeUndefined();
      after.delivery.answered({ ...answer(true, loss), consumer_start: start });
      await turn();
      const next = after.registration();
      expect(next.confirmed_gap).toEqual(loss);
      expect(rows).toHaveLength(loss === LOWER ? 2 : 1);
      expect(next.resume).toEqual({ stream_id: STREAM, seq: expected });
      after.delivery.answered(answer(false));
      expect(after.registration().confirmed_gap).toBeUndefined();
      expect(after.delivery.snapshot().gap_notice_id).toBeUndefined();
    });
  }

  test("a second loss on the frame after an answer's loss is told too", () => {
    const { delivery, told } = setup();
    delivery.registration();
    delivery.answered(answer(true, FIRST));
    delivery.receive(frame(200, true, SECOND));

    expect(told.map((notice) => notice.kind)).toEqual(["retention_gap", "retention_gap"]);
  });

  for (const first of ["answer", "frame"] as const) {
    test(`one loss on the ${first} first and then on both is confirmed once its row and record are durable`, async () => {
      const row = Promise.withResolvers<void>();
      const record = Promise.withResolvers<void>();
      const started: KeyedNotice[] = [];
      const { delivery, handed, persisted, registration, told } = setup(async (notice) => {
        started.push(notice);
        await row.promise;
        await record.promise;
      });
      registration();
      if (first === "answer") delivery.answered(answer(true, FIRST));
      delivery.receive(frame(200, true, FIRST));
      delivery.answered(answer(true, { ...FIRST }));
      delivery.receive(frame(201, true, { ...FIRST }));
      await turn();

      expect(keys(started)).toEqual([FIRST]);
      expect(started[0]?.kind).toBe("retention_gap");
      expect(started[0]?.message).toBeString();
      expect(told).toEqual([]);
      expect(handed.map((received) => received.streamSeq)).toEqual([200, 201]);
      expect(registration().confirms_gap).toBe(true);
      expect(registration().confirmed_gap).toBeUndefined();

      row.resolve();
      await turn();
      expect(registration().confirmed_gap).toBeUndefined();

      const writes = persisted.length;
      record.resolve();
      await turn();
      expect(registration().confirmed_gap).toEqual(FIRST);
      expect(persisted.slice(writes)).toEqual([
        {
          resume: { stream_id: STREAM, seq: 199 },
          follows: {},
          gap_notice_id: "199:stream-gap:101",
        },
      ]);
      expect(started).toHaveLength(1);
    });
  }

  test("the key of a relay's own start goes back exactly as the listener sent it", async () => {
    const sent = '{"stream_id":"front:start:stream-gap","sequence":1798696800123456}';
    const { delivery, registration } = setup(async () => {});
    registration();
    delivery.receive(frame(200, true, JSON.parse(sent)));
    await turn();
    expect(JSON.stringify(registration().confirmed_gap)).toBe(sent);
  });

  test("a pending gap does not block first handling, ordered admission or frame progress", async () => {
    const writing = Promise.withResolvers<void>();
    const placing = Promise.withResolvers<void>();
    const { delivery, handed, progress, registration, replies } = setup(
      () => writing.promise,
      (received) => (received.streamSeq === 200 ? placing.promise : undefined)
    );
    const token = "BCDEFGHIJKLMNOPQRSTUVWXYZA";
    const proof = `_INBOX.relay.${SESSION}.first.${token}`;
    const reply = `_INBOX.relay.${SESSION}.${token}.ABCDEFGHIJKLMNOPQRSTUVWXYZ`;
    const first = frame(200, true, FIRST);
    const headers: Record<string, string> = {
      "Envoy-First-Handling": delivery.epoch().id,
      "Envoy-First-Handling-Reply": proof,
    };
    delivery.receive({
      ...first,
      reply,
      headers: { get: (name) => headers[name] ?? first.headers?.get(name) },
    });
    delivery.receive(frame(201, false));
    progress();

    expect(handed.map((received) => received.streamSeq)).toEqual([200]);
    expect(replies.filter(([to]) => to === reply)).toEqual([]);
    expect(replies).toContainEqual(["_INBOX.gap.201", "progress"]);
    const claimed = handed[0]?.claimFirstHandling?.();
    expect(claimed).toEqual({ token, key: expect.any(String) });
    expect(replies).toContainEqual([proof, `first:v1:${claimed?.key}`]);
    expect(replies).toContainEqual([reply, "received"]);
    progress();
    expect(replies).toContainEqual([reply, "progress"]);
    expect(registration().confirmed_gap).toBeUndefined();
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 199 });

    placing.resolve();
    await turn();
    expect(handed.map((received) => received.streamSeq)).toEqual([200, 201]);
    expect(registration().confirmed_gap).toBeUndefined();
    handed[0]?.done();
    handed[1]?.done();
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 201 });
    writing.resolve();
    await turn();
    expect(registration().confirmed_gap).toEqual(FIRST);
  });

  test("a frame with a damaged loss key is handed over, and its loss is told without a key and never confirmed", async () => {
    const started: KeyedNotice[] = [];
    const { delivery, handed, registration, replies, told } = setup(async (notice) => {
      started.push(notice);
    });
    const damaged = frame(200, true, FIRST);
    delivery.receive({
      ...damaged,
      headers: {
        get: (name) => (name === "Envoy-Gap-Stream-Seq" ? "" : damaged.headers?.get(name)),
      },
    });
    await turn();

    expect(started).toEqual([]);
    expect(told).toEqual([
      {
        kind: "retention_gap",
        message: expect.any(String),
        id: `retention-gap:${STREAM}:199`,
        stream: STREAM,
        floor: 199,
      },
    ]);
    expect(handed.map(({ streamSeq }) => streamSeq)).toEqual([200]);
    expect(replies).not.toContainEqual(["_INBOX.gap.200", "done"]);
    expect(registration().confirmed_gap).toBeUndefined();
  });

  test("a loss is the same loss in whatever order its key's fields come", async () => {
    const writing = Promise.withResolvers<void>();
    const started: KeyedNotice[] = [];
    const { delivery } = setup(async (notice) => {
      started.push(notice);
      await writing.promise;
    });
    delivery.registration();
    delivery.answered(answer(true, { sequence: 101, stream_id: STREAM }));
    delivery.answered(answer(true, FIRST));
    await turn();

    expect(keys(started)).toEqual([FIRST]);
    writing.resolve();
    await turn();
  });

  test("the same sequence in another stream is a different pending loss", async () => {
    const writing = Promise.withResolvers<void>();
    const started: KeyedNotice[] = [];
    const { delivery } = setup(async (notice) => {
      started.push(notice);
      await writing.promise;
    });
    delivery.registration();
    delivery.answered(answer(true, FIRST));
    delivery.answered(answer(true, { stream_id: "other-stream", sequence: 101 }));
    await turn();

    expect(keys(started)).toEqual([FIRST, { stream_id: "other-stream", sequence: 101 }]);
    writing.resolve();
    await turn();
  });

  test("the answer to a confirmation can name another loss, at a lower sequence and the same resume point", async () => {
    const started: KeyedNotice[] = [];
    const { delivery, registration } = setup(async (notice) => {
      started.push(notice);
    });
    delivery.restore({ resume: { stream_id: STREAM, seq: 300 }, follows: {} });
    registration();
    delivery.answered(answer(true, FIRST));
    await turn();
    expect(registration().confirmed_gap).toEqual(FIRST);

    delivery.answered(answer(true, LOWER));
    await turn();
    expect(keys(started)).toEqual([FIRST, LOWER]);
    expect(registration().confirmed_gap).toEqual(LOWER);
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 199 });
  });

  test("losses that arrive while the first is still being written are each confirmed", async () => {
    const writing = Promise.withResolvers<void>();
    const started: KeyedNotice[] = [];
    const { delivery, registration } = setup(async (notice) => {
      started.push(notice);
      await writing.promise;
    });
    registration();
    delivery.answered(answer(true, FIRST));
    delivery.receive(frame(200, true, SECOND));
    delivery.answered(answer(true, LOWER));
    await turn();
    expect(registration().confirmed_gap).toBeUndefined();

    writing.resolve();
    await turn();
    const confirmed: Array<EnvoyGapKey | undefined> = [];
    for (let round = 0; round < 4; round += 1) {
      confirmed.push(registration().confirmed_gap);
      delivery.answered(answer(false));
    }
    expect(keys(started)).toEqual([FIRST, SECOND, LOWER]);
    expect(confirmed).toEqual([FIRST, SECOND, LOWER, undefined]);
  });

  test("a confirmation is sent again until a registration that carried it is answered without the loss", async () => {
    const { rows, durableGap } = recordingHost();
    const { delivery, registration } = setup(durableGap);
    registration();
    delivery.answered(answer(true, FIRST));
    await turn();

    expect(registration().confirmed_gap).toEqual(FIRST);
    expect(registration().confirmed_gap).toEqual(FIRST);
    delivery.answered(answer(true, FIRST));
    await turn();
    expect(registration().confirmed_gap).toEqual(FIRST);
    delivery.answered(answer(false));
    expect(registration().confirmed_gap).toBeUndefined();
    expect(rows).toHaveLength(1);
  });

  test("a restarted session confirms a loss its host has recorded, without a second row", async () => {
    const { rows, durableGap } = recordingHost();
    const before = setup(durableGap);
    before.registration();
    before.delivery.answered(answer(true, FIRST));
    await turn();
    expect(rows).toHaveLength(1);

    const after = setup(durableGap);
    after.delivery.restore(before.delivery.snapshot());
    expect(after.registration().confirmed_gap).toBeUndefined();
    after.delivery.answered(answer(true, FIRST));
    await turn();
    expect(after.registration().confirmed_gap).toEqual(FIRST);
    expect(rows).toHaveLength(1);
  });

  test("a loss the host could not record is told at each repeat, however many failed", async () => {
    let attempts = 0;
    const { delivery, logs, registration, replies } = setup(async () => {
      attempts += 1;
      if (attempts <= 4) throw new Error("the record store is unavailable");
    });
    for (let round = 0; round < 4; round += 1) {
      registration();
      delivery.answered(answer(true, FIRST));
      await turn();
      expect(registration().confirmed_gap).toBeUndefined();
    }
    delivery.receive(frame(200, true, FIRST));
    await turn();

    expect(attempts).toBe(5);
    expect(registration().confirmed_gap).toEqual(FIRST);
    expect(logs.filter((line) => line.includes("gap"))).toHaveLength(4);
    expect(replies).toEqual([["_INBOX.gap.200", "received"]]);
  });

  test("a host that throws before it returns a promise is asked again at the next repeat", async () => {
    let attempts = 0;
    const { delivery, logs, registration } = setup(() => {
      attempts += 1;
      if (attempts === 1) throw new Error("the record store did not open");
      return Promise.resolve();
    });
    registration();
    delivery.answered(answer(true, FIRST));
    await turn();
    expect(registration().confirmed_gap).toBeUndefined();

    delivery.answered(answer(true, FIRST));
    await turn();
    expect(registration().confirmed_gap).toEqual(FIRST);
    expect(logs.filter((line) => line.includes("gap"))).toHaveLength(1);
  });

  test("a host with only the plain gap callback is told once and confirms nothing", async () => {
    const { delivery, registration, told } = setup();
    registration();
    delivery.answered(answer(true, FIRST));
    delivery.receive(frame(200, true, FIRST));
    await turn();

    expect(told).toHaveLength(1);
    expect(registration()).not.toHaveProperty("confirms_gap");
    expect(registration()).not.toHaveProperty("confirmed_gap");
  });

  test("a plain host sees a genuinely different key as a second notice", async () => {
    const { delivery, registration, told } = setup();
    registration();
    delivery.answered(answer(true, FIRST));
    await turn();
    expect(told).toHaveLength(1);
    expect(told[0]?.key).toEqual(FIRST);

    registration();
    delivery.answered(answer(true, SECOND));
    await turn();
    expect(told).toHaveLength(2);
    expect(told[1]?.key).toEqual(SECOND);
    expect(registration()).not.toHaveProperty("confirmed_gap");
  });

  test("a plain host that throws on a keyed gap retries on the next delivery of that key", async () => {
    let calls = 0;
    const told: ConsumerGapNotice[] = [];
    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          calls += 1;
          if (calls === 1) throw new Error("display failed");
          told.push(notice);
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => false },
      persist: () => true,
      now: () => AT,
    });
    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered(answer(true, FIRST));
    expect(calls).toBe(1);
    expect(told).toHaveLength(0);

    delivery.registration();
    delivery.answered(answer(true, FIRST));
    expect(calls).toBe(2);
    expect(told).toHaveLength(1);
    expect(told[0]?.key).toEqual(FIRST);
  });

  test("a plain host whose async gap display rejects retries on the next delivery", async () => {
    let calls = 0;
    const told: ConsumerGapNotice[] = [];
    const resolvers: Array<{
      promise: Promise<void>;
      resolve: () => void;
      reject: (reason?: unknown) => void;
    }> = [];
    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          calls += 1;
          const r = Promise.withResolvers<void>();
          resolvers.push(r);
          told.push(notice);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => false },
      persist: () => true,
      now: () => AT,
    });
    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered(answer(true, FIRST));
    expect(calls).toBe(1);

    resolvers[0]!.reject(new Error("async display failed"));
    await turn();

    delivery.registration();
    delivery.answered(answer(true, FIRST));
    expect(calls).toBe(2);
    expect(told).toHaveLength(2);
  });

  test("a plain host with a pending keyed write suppresses the same key until resolved", async () => {
    const told: ConsumerGapNotice[] = [];
    const resolvers: Array<{
      promise: Promise<void>;
      resolve: () => void;
      reject: (reason?: unknown) => void;
    }> = [];
    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          const r = Promise.withResolvers<void>();
          resolvers.push(r);
          told.push(notice);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => false },
      persist: () => true,
      now: () => AT,
    });
    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered(answer(true, FIRST));
    expect(told).toHaveLength(1);

    delivery.registration();
    delivery.answered(answer(true, FIRST));
    expect(told).toHaveLength(1);

    resolvers[0]!.resolve();
    await turn();

    delivery.registration();
    delivery.answered(answer(true, FIRST));
    expect(told).toHaveLength(1);
  });

  test("a session restarted on a host without durable gaps drops the capability and the confirmation", async () => {
    const { durableGap } = recordingHost();
    const before = setup(durableGap);
    before.registration();
    before.delivery.answered(answer(true, FIRST));
    await turn();
    expect(before.registration().confirmed_gap).toEqual(FIRST);

    const after = setup();
    after.delivery.restore(before.delivery.snapshot());
    expect(after.registration()).not.toHaveProperty("confirms_gap");
    expect(after.registration()).not.toHaveProperty("confirmed_gap");
  });

  test("a gap with no key goes to the plain callback and is never confirmed", async () => {
    const started: KeyedNotice[] = [];
    const { delivery, registration, told } = setup(async (notice) => {
      started.push(notice);
    });
    registration();
    delivery.answered(answer(true));
    delivery.receive(frame(200, true));
    await turn();

    expect(told).toHaveLength(1);
    expect(started).toEqual([]);
    expect(registration().confirms_gap).toBe(true);
    expect(registration().confirmed_gap).toBeUndefined();
  });

  test("a keyless gap on the frame after a keyed answer is that answer's gap", async () => {
    const { rows, durableGap } = recordingHost();
    const { delivery, told } = setup(durableGap);
    delivery.registration();
    delivery.answered(answer(true, FIRST));
    delivery.receive(frame(200, true));
    await turn();

    expect(rows).toHaveLength(1);
    expect(told).toEqual([]);
  });

  test("a write that ends after the session closed confirms nothing and asks for no registration", async () => {
    const writing = Promise.withResolvers<void>();
    const started: KeyedNotice[] = [];
    const { delivery, persisted, registration } = setup(async (notice) => {
      started.push(notice);
      await writing.promise;
    });
    registration();
    delivery.answered(answer(true, FIRST));
    expect(keys(started)).toEqual([FIRST]);

    delivery.close();
    const writes = persisted.length;
    writing.resolve();
    await turn();
    delivery.answered({ ...answer(true, SECOND), stream_id: "later-stream", consumer_start: 300 });
    await turn();

    expect(keys(started)).toEqual([FIRST]);
    expect(registration().confirmed_gap).toBeUndefined();
    expect(persisted).toHaveLength(writes);
  });

  test("a session that closed carries no confirmation it had not sent", async () => {
    const { delivery, registration } = setup(recordingHost().durableGap);
    registration();
    delivery.answered(answer(true, FIRST));
    await turn();
    expect(registration().confirmed_gap).toEqual(FIRST);

    delivery.close();
    expect(registration().confirmed_gap).toBeUndefined();
  });

  test("a plain-host key accepted before gapDisplayed is retried on restart, then suppressed after display", () => {
    const { delivery, told, persisted } = setup();
    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });
    delivery.registration();
    delivery.answered(answer(true, FIRST));
    expect(told).toHaveLength(1);

    const snap = delivery.snapshot();
    expect(snap.gap_keys).toBeUndefined();

    const restarted = setup();
    restarted.delivery.restore(snap);
    restarted.delivery.registration();
    restarted.delivery.answered(answer(true, FIRST));
    expect(restarted.told).toHaveLength(1);
    expect(restarted.told[0]?.key).toEqual(FIRST);

    restarted.delivery.gapDisplayed();
    const displayedSnap = restarted.delivery.snapshot();
    expect(displayedSnap.gap_keys).toEqual([`${STREAM}:${FIRST.sequence}`]);

    const third = setup();
    third.delivery.restore(displayedSnap);
    third.delivery.registration();
    third.delivery.answered(answer(true, FIRST));
    expect(third.told).toHaveLength(0);

    third.delivery.receive(frame(200, true, FIRST));
    expect(third.told).toHaveLength(0);
  });

  test("a pending key (Promise not resolved) is retried on restart, then suppressed after display", async () => {
    const pending = Promise.withResolvers<void>();
    const told: ConsumerGapNotice[] = [];
    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          told.push(notice);
          return pending.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => false },
      persist: () => true,
      now: () => AT,
    });
    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });
    delivery.registration();
    delivery.answered(answer(true, FIRST));
    expect(told).toHaveLength(1);

    const snap = delivery.snapshot();
    expect(snap.gap_pending).toBe(true);
    expect(snap.gap_keys).toBeUndefined();

    const restarted = setup();
    restarted.delivery.restore(snap);
    restarted.delivery.registration();
    restarted.delivery.answered(answer(true, FIRST));
    expect(restarted.told).toHaveLength(1);
    expect(restarted.told[0]?.key).toEqual(FIRST);

    restarted.delivery.gapDisplayed();
    const displayedSnap = restarted.delivery.snapshot();
    expect(displayedSnap.gap_keys).toEqual([`${STREAM}:${FIRST.sequence}`]);

    const third = setup();
    third.delivery.restore(displayedSnap);
    third.delivery.registration();
    third.delivery.answered(answer(true, FIRST));
    expect(third.told).toHaveLength(0);
  });

  test("displayed keys from one key survive when a different key is pending", () => {
    const { delivery, told } = setup();
    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });
    delivery.registration();
    delivery.answered(answer(true, FIRST));
    expect(told).toHaveLength(1);

    delivery.gapDisplayed();
    const afterFirst = delivery.snapshot();
    expect(afterFirst.gap_keys).toEqual([`${STREAM}:${FIRST.sequence}`]);

    delivery.registration();
    delivery.answered(answer(true, SECOND));
    expect(told).toHaveLength(2);

    const snap = delivery.snapshot();
    expect(snap.gap_keys).toEqual([`${STREAM}:${FIRST.sequence}`]);

    delivery.gapDisplayed();
    const bothSnap = delivery.snapshot();
    expect(bothSnap.gap_keys).toEqual(
      expect.arrayContaining([`${STREAM}:${FIRST.sequence}`, `${STREAM}:${SECOND.sequence}`])
    );
  });

  test("a durable host does not persist gap_keys and uses its own confirmation on restart", async () => {
    const { rows, durableGap } = recordingHost();
    const before = setup(durableGap);
    before.registration();
    before.delivery.answered(answer(true, FIRST));
    await turn();
    expect(rows).toHaveLength(1);
    expect(before.registration().confirmed_gap).toEqual(FIRST);

    const snap = before.delivery.snapshot();
    expect(snap.gap_keys).toBeUndefined();

    before.delivery.gapDisplayed();
    const afterDisplay = before.delivery.snapshot();
    expect(afterDisplay.gap_keys).toBeUndefined();

    const after = setup(durableGap);
    after.delivery.restore(afterDisplay);
    after.delivery.answered(answer(true, FIRST));
    await turn();
    expect(after.registration().confirmed_gap).toEqual(FIRST);
    expect(rows).toHaveLength(1);
  });

  test("a rejected write after display of another key does not suppress the rejected key on restart", async () => {
    const entered: ConsumerGapNotice[] = [];
    const delayed = Promise.withResolvers<void>();
    const writes: ConsumerDeliverySnapshot[] = [];
    const prior = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (n) => {
          entered.push(n);
          if (entered.length === 2) return delayed.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => false },
      persist: (x) => {
        writes.push(x);
        return true;
      },
      now: () => AT,
    });
    prior.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });
    prior.registration();
    prior.answered(answer(true, FIRST));
    prior.registration();
    prior.answered(answer(true, SECOND));
    await turn();
    expect(entered.map((n) => n.key)).toEqual([FIRST, SECOND]);

    prior.gapDisplayed();
    delayed.reject(new Error("second write failed"));
    await turn();

    const saved = JSON.parse(JSON.stringify(writes.at(-1)));
    expect(saved.gap_pending).toBe(true);
    expect(saved.gap_keys).toEqual([`${STREAM}:${FIRST.sequence}`]);

    const later = setup();
    later.delivery.restore(saved);
    later.delivery.registration();
    later.delivery.answered(answer(true, SECOND));
    await turn();
    expect(later.told.map((n) => n.key)).toEqual([SECOND]);

    later.delivery.gapDisplayed();
    later.delivery.registration();
    later.delivery.answered(answer(true, FIRST));
    await turn();
    expect(later.told.map((n) => n.key)).toEqual([SECOND]);
  });

  for (const pendingFirst of [false, true]) {
    for (const behavior of ["interrupted", "rejected"] as const) {
      test(`${pendingFirst ? "first" : "second"} write ${behavior}: restart retries the lost key`, async () => {
        const pending = pendingFirst ? FIRST : SECOND;
        const shown = pendingFirst ? SECOND : FIRST;
        const observed: ConsumerGapNotice[] = [];
        const delayed = Promise.withResolvers<void>();
        const writes: ConsumerDeliverySnapshot[] = [];
        const prior = createConsumerDelivery({
          sessionID: SESSION,
          host: {
            deliver: () => undefined,
            gap: (n) => {
              observed.push(n);
              if (n.key?.sequence === pending.sequence) return delayed.promise;
            },
            log: () => undefined,
          },
          publish: () => undefined,
          ledger: { delivered: () => false, liveFailed: async () => false },
          persist: (x) => {
            writes.push(x);
            return true;
          },
          now: () => AT,
        });
        prior.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });
        prior.registration();
        prior.answered(answer(true, FIRST));
        prior.registration();
        prior.answered(answer(true, SECOND));
        await turn();
        expect(observed.map((n) => n.key)).toEqual([FIRST, SECOND]);

        prior.gapDisplayed();
        if (behavior === "rejected") {
          delayed.reject(new Error("write failed"));
          await turn();
        }

        const saved = JSON.parse(JSON.stringify(writes.at(-1)));
        const later = setup();
        later.delivery.restore(saved);
        later.delivery.registration();
        later.delivery.answered(answer(true, pending));
        await turn();
        expect(later.told.map((n) => n.key)).toEqual([pending]);

        later.delivery.gapDisplayed();
        later.delivery.registration();
        later.delivery.answered(answer(true, shown));
        await turn();
        expect(later.told.map((n) => n.key)).toEqual([pending]);
      });
    }
  }

  for (const old of ["accept", "reject"] as const) {
    test(`old ${old} after restore with same key does not change state`, async () => {
      const prior = Promise.withResolvers<void>();
      const current = Promise.withResolvers<void>();
      const seen: ConsumerGapNotice[] = [];
      const delivery = createConsumerDelivery({
        sessionID: SESSION,
        host: {
          deliver: () => undefined,
          gap: (n) => {
            seen.push(n);
            return seen.length === 1 ? prior.promise : current.promise;
          },
          log: () => undefined,
        },
        publish: () => undefined,
        ledger: { delivered: () => false, liveFailed: async () => false },
        persist: () => true,
        now: () => AT,
      });
      const start = { resume: { stream_id: STREAM, seq: 100 }, follows: {} };
      delivery.restore(start);
      delivery.registration();
      delivery.answered(answer(true, FIRST));
      await turn();

      delivery.restore(start);
      delivery.registration();
      delivery.answered(answer(true, FIRST));
      await turn();
      expect(seen.map((n) => n.key)).toEqual([FIRST, FIRST]);
      const before = JSON.parse(JSON.stringify(delivery.snapshot()));

      if (old === "accept") prior.resolve();
      else prior.reject(new Error("replaced"));
      await turn();
      expect(JSON.parse(JSON.stringify(delivery.snapshot()))).toEqual(before);

      delivery.registration();
      delivery.answered(answer(true, FIRST));
      await turn();
      expect(seen).toHaveLength(2);

      current.reject(new Error("interrupted"));
      await turn();
      delivery.registration();
      delivery.answered(answer(true, FIRST));
      await turn();
      expect(seen).toHaveLength(3);
    });
  }

  for (const outcome of ["accepted", "rejected"] as const) {
    test(`old keyed write ${outcome} after stream replacement does not change new stream state`, async () => {
      const old = Promise.withResolvers<void>();
      const shown: ConsumerGapNotice[] = [];
      const delivery = createConsumerDelivery({
        sessionID: SESSION,
        host: {
          deliver: () => undefined,
          gap: (n) => {
            shown.push(n);
            if (shown.length === 1) return old.promise;
          },
          log: () => undefined,
        },
        publish: () => undefined,
        ledger: { delivered: () => false, liveFailed: async () => false },
        persist: () => true,
        now: () => AT,
      });
      delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });
      delivery.registration();
      delivery.answered(answer(true, FIRST));
      await turn();

      delivery.registration();
      delivery.answered({
        ...answer(true),
        stream_id: "new-stream",
        consumer_start: 1,
      });
      await turn();
      delivery.gapDisplayed();
      expect(shown).toHaveLength(2);
      const good = JSON.parse(JSON.stringify(delivery.snapshot()));
      expect(good.resume.stream_id).toBe("new-stream");

      if (outcome === "accepted") old.resolve();
      else old.reject(new Error("prior stream"));
      await turn();
      expect(JSON.parse(JSON.stringify(delivery.snapshot()))).toEqual(good);

      delivery.registration();
      delivery.answered({
        ...answer(false),
        stream_id: "new-stream",
        consumer_start: 1,
      });
      await turn();
      expect(shown).toHaveLength(2);
    });
  }

  test("a pending relay key is retried after a different accepted key is displayed", async () => {
    const pending = Promise.withResolvers<void>();
    const told: ConsumerGapNotice[] = [];
    let calls = 0;
    const writes: ConsumerDeliverySnapshot[] = [];
    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (n) => {
          told.push(n);
          calls += 1;
          if (calls === 1) return pending.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => false },
      persist: (x) => {
        writes.push(x);
        return true;
      },
      now: () => AT,
    });
    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });
    delivery.receive(frame(200, true, FIRST));
    expect(told).toHaveLength(1);
    expect(told[0]?.key).toEqual(FIRST);

    delivery.registration();
    delivery.answered(answer(true, SECOND));
    expect(told).toHaveLength(2);
    delivery.gapDisplayed();

    const snap = writes.at(-1)!;
    expect(snap.gap_keys).toEqual([`${STREAM}:${SECOND.sequence}`]);

    const later = setup();
    later.delivery.restore(snap);
    later.delivery.registration();
    later.delivery.answered(answer(true, FIRST));
    await turn();
    expect(later.told.map((n) => n.key)).toEqual([FIRST]);
  });

  test("a pending answer key is retried after stream recreation and display", async () => {
    const pending = Promise.withResolvers<void>();
    const told: ConsumerGapNotice[] = [];
    let calls = 0;
    const writes: ConsumerDeliverySnapshot[] = [];
    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (n) => {
          told.push(n);
          calls += 1;
          if (calls === 1) return pending.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => false },
      persist: (x) => {
        writes.push(x);
        return true;
      },
      now: () => AT,
    });
    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });
    delivery.registration();
    delivery.answered(answer(true, FIRST));
    expect(told).toHaveLength(1);

    delivery.registration();
    delivery.answered({
      ...answer(true),
      stream_id: "new-stream",
      consumer_start: 1,
    });
    await turn();
    delivery.gapDisplayed();
    expect(told).toHaveLength(2);

    const snap = writes.at(-1)!;
    expect(snap.gap_keys).toBeUndefined();

    const later = setup();
    later.delivery.restore(snap);
    later.delivery.registration();
    later.delivery.answered({ ...answer(true, FIRST), stream_id: "new-stream", consumer_start: 1 });
    await turn();
    expect(later.told.map((n) => n.key)).toEqual([FIRST]);
  });

  test("an accepted relay key is suppressed after display and restart", async () => {
    const writes: ConsumerDeliverySnapshot[] = [];
    const { delivery, told } = setup();
    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });
    delivery.receive(frame(200, true, FIRST));
    expect(told).toHaveLength(1);

    delivery.gapDisplayed();
    const snap = delivery.snapshot();
    expect(snap.gap_keys).toEqual([`${STREAM}:${FIRST.sequence}`]);

    const later = setup();
    later.delivery.restore(snap);
    later.delivery.registration();
    later.delivery.answered(answer(true, FIRST));
    await turn();
    expect(later.told).toHaveLength(0);
  });

  for (const scenario of [
    { label: "new", resume: undefined, replaced: false },
    { label: "same", resume: { stream_id: STREAM, seq: 100 }, replaced: false },
    { label: "replaced", resume: { stream_id: "earlier-stream", seq: 100 }, replaced: true },
  ] as const) {
    test(`overlapping identical relay key while first write is pending on ${scenario.label} stream`, async () => {
      const pending = Promise.withResolvers<void>();
      const keyed: ConsumerGapNotice[] = [];
      const replaced: ConsumerGapNotice[] = [];
      let keyedCalls = 0;
      const writes: ConsumerDeliverySnapshot[] = [];
      const delivery = createConsumerDelivery({
        sessionID: SESSION,
        host: {
          deliver: () => undefined,
          gap: (n) => {
            if (n.kind === "stream_recreated") {
              replaced.push(n);
              return;
            }
            keyed.push(n);
            keyedCalls += 1;
            if (keyedCalls === 1) return pending.promise;
          },
          log: () => undefined,
        },
        publish: () => undefined,
        ledger: { delivered: () => false, liveFailed: async () => false },
        persist: (x) => {
          writes.push(x);
          return true;
        },
        now: () => AT,
      });
      if (scenario.resume !== undefined) {
        delivery.restore({ resume: scenario.resume, follows: {} });
      }
      delivery.registration();
      delivery.receive(frame(200, true, FIRST));
      await turn();
      delivery.receive(frame(201, true, FIRST));
      await turn();
      expect(keyed).toHaveLength(1);
      if (scenario.replaced) {
        expect(replaced).toHaveLength(1);
        expect(replaced[0]?.kind).toBe("stream_recreated");
      }

      pending.resolve();
      await turn();
      delivery.gapDisplayed();
      const snap = writes.at(-1)!;
      expect(snap.gap_keys).toEqual([`${FIRST.stream_id}:${FIRST.sequence}`]);

      const later = setup();
      later.delivery.restore(snap);
      later.delivery.registration();
      later.delivery.answered({ ...answer(true, FIRST), stream_id: STREAM, consumer_start: 200 });
      await turn();
      expect(later.told).toHaveLength(0);
    });
  }
});
