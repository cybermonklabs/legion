import { expect, test } from "bun:test";
import {
  type ConsumerDeliveryHost,
  type ConsumerDeliverySnapshot,
  type ConsumerGapNotice,
  createConsumerDelivery,
  deliverSubject,
} from "../consumer-delivery";
import type { RelayMessage } from "../relay-frame";
import { AGENT, SESSION } from "./consumer-session";

const STREAM = "stream-gap";
const AT = Date.parse("2026-12-27T00:00:00Z");

function frame(seq: number): RelayMessage {
  const headers: Record<string, string> = {
    "Envoy-Subject": AGENT,
    "Envoy-Stream-Seq": String(seq),
    "Envoy-Stream-Id": STREAM,
    "Envoy-Delivered": "1",
    "Envoy-Stored-At": new Date(AT + 1_000).toISOString(),
    "Envoy-Gap": "true",
  };
  return {
    data: JSON.stringify({ source: "agent", event_id: `evt-${seq}` }),
    reply: `_INBOX.gap.${seq}`,
    headers: { get: (name) => headers[name] ?? "" },
  };
}

const start = { resume: { stream_id: STREAM, seq: 100 }, follows: {} };
const queued = () => undefined;
const writing = () => Promise.withResolvers<void>().promise;

function open(gap: ConsumerDeliveryHost["gap"], saved: ConsumerDeliverySnapshot = start) {
  const notices: ConsumerGapNotice[] = [];
  const savedAtReceipt: ConsumerDeliverySnapshot[] = [];
  let latest = saved;
  const delivery = createConsumerDelivery({
    sessionID: SESSION,
    ledger: { delivered: () => true, liveFailed: async () => false },
    host: {
      deliver: (entry) => entry.done(),
      gap: (notice) => {
        notices.push(notice);
        return gap(notice);
      },
      log: () => undefined,
    },
    publish: (_, body) => {
      if (body === "received") savedAtReceipt.push(latest);
    },
    persist: (position) => {
      latest = structuredClone(position);
      return true;
    },
    now: () => AT,
  });
  delivery.restore(saved);
  return {
    delivery,
    notices,
    savedAtReceipt,
    saved: () => latest,
    answer(floor?: number) {
      delivery.registration();
      delivery.answered({
        mode: "consumer",
        subject: deliverSubject(SESSION),
        stream_id: STREAM,
        gap: floor !== undefined,
        ...(floor === undefined ? {} : { consumer_start: floor + 1 }),
      });
    },
  };
}

test("a later gap frame on the same stream has a different notice identity", () => {
  const host = open(writing);
  host.delivery.receive(frame(151));
  host.delivery.gapDisplayed();
  host.delivery.receive(frame(301));
  expect(host.notices.map(({ stream, floor }) => [stream, floor])).toEqual([
    [STREAM, 150],
    [STREAM, 300],
  ]);
});

for (const earlier of [false, true]) {
  test(`an unanswered write restarts with its own floor after ${earlier ? "one loss" : "no loss"}`, async () => {
    const host = open((notice) => (notice.floor === 150 ? Promise.resolve() : writing()));
    if (earlier) {
      host.answer(150);
      await Promise.resolve();
      host.delivery.gapDisplayed();
    }
    host.answer(300);
    const saved = host.saved();
    expect(saved.gap_pending).toBe(true);
    expect(saved.gap_floor).toBe(earlier ? 150 : undefined);
    const fresh = open(writing, saved);
    fresh.answer();
    expect(fresh.notices).toMatchObject([{ stream: STREAM, floor: 300 }]);
    fresh.delivery.gapDisplayed();
    expect(fresh.saved().gap_pending).toBeUndefined();
  });
}

for (const tell of [queued, writing]) {
  test(`a ${tell.name} frame notice survives receipt and restart`, () => {
    const first = open(tell);
    first.delivery.receive(frame(151));
    expect(first.savedAtReceipt).toMatchObject([{ gap_pending: true }]);
    expect(first.saved().resume?.seq).toBe(100);
    expect(first.saved().waiting_gap).toEqual({
      id: `retention-gap:${STREAM}:150`,
      stream: STREAM,
      floor: 150,
    });
    expect(first.saved().gap_notice_id).toBeUndefined();
    const fresh = open(tell, first.saved());
    fresh.answer();
    expect(fresh.notices).toMatchObject([{ stream: STREAM, floor: 150 }]);
  });
}

for (const reply of [undefined, 150]) {
  test(`a queued retelling survives two restarts when the resumed answer reports ${reply ?? "no loss"}`, () => {
    const first = open(queued);
    first.answer(150);
    const second = open(queued, first.saved());
    second.answer(reply);
    expect(second.notices).toHaveLength(1);
    second.answer();
    expect(second.notices).toHaveLength(1);
    const third = open(() => "stored", second.saved());
    third.answer();
    expect(third.notices).toMatchObject([{ stream: STREAM, floor: 150 }]);
    expect(third.saved().gap_pending).toBeUndefined();
    const fourth = open(queued, third.saved());
    fourth.answer();
    expect(fourth.notices).toHaveLength(0);
  });
}

test("the next stored notice takes no pending state from a previous handoff", () => {
  const host = open((notice) => (notice.floor === 150 ? undefined : "stored"));
  host.answer(150);
  expect(host.saved().gap_pending).toBe(true);
  host.delivery.gapDisplayed();
  host.answer(300);
  expect(host.saved().gap_floor).toBe(300);
  expect(host.saved().gap_pending).toBeUndefined();
  expect(host.saved().waiting_gap).toBeUndefined();
});

function delayedWrite() {
  const replies: string[] = [];
  const save = Promise.withResolvers<void>();
  const logging: string[] = [];
  const delivery = createConsumerDelivery({
    sessionID: SESSION,
    ledger: { delivered: () => true, liveFailed: async () => false },
    host: {
      gap: writing,
      deliver: (entry) => entry.done(),
      log: (message) => logging.push(message),
    },
    publish: (reply, body) => replies.push(`${reply} ${body}`),
    persist: () => save.promise,
    now: () => AT,
  });
  delivery.restore(start);
  return { delivery, save, replies, logging };
}

const ordinary = (seq: number) => {
  const original = frame(seq);
  return {
    ...original,
    headers: {
      get: (name: string) => (name === "Envoy-Gap" ? "" : (original.headers?.get(name) ?? "")),
    },
  };
};

test("a frame after an unsaved gap waits in order through a hold", async () => {
  const { delivery, replies, save } = delayedWrite();
  delivery.receive(frame(151));
  delivery.receive(ordinary(152));
  expect(replies).toEqual([]);
  delivery.hold();
  save.resolve();
  await new Promise<void>((resolve) => queueMicrotask(resolve));
  expect(replies).toEqual(["_INBOX.gap.151 received", "_INBOX.gap.151 done"]);
  delivery.resume();
  expect(replies.slice(2)).toEqual(["_INBOX.gap.152 received", "_INBOX.gap.152 done"]);
});

test("a refused gap write leaves the frame for redelivery at its previous position", async () => {
  const { delivery, replies, save, logging } = delayedWrite();
  delivery.receive(frame(151));
  void save.promise.catch(() => undefined);
  save.reject(new Error("write refused"));
  await new Promise<void>((resolve) => queueMicrotask(resolve));
  expect(replies).toEqual(["_INBOX.gap.151 nak"]);
  expect(delivery.resumePoint()).toEqual(start.resume);
  expect(logging.length).toBeGreaterThan(0);
});

test("closing while saving cannot give a later receipt or release the waiting frames", async () => {
  const { delivery, replies, save } = delayedWrite();
  delivery.receive(frame(151));
  delivery.receive(ordinary(152));
  delivery.close();
  save.resolve();
  await new Promise<void>((resolve) => queueMicrotask(resolve));
  expect(replies).toEqual([]);
});

test("an ordinary frame needs no gap write before receipt", () => {
  const { delivery, replies } = delayedWrite();
  delivery.receive(ordinary(151));
  expect(replies).toEqual(["_INBOX.gap.151 received", "_INBOX.gap.151 done"]);
});

test("a refused save gives later frames back without advancing past the loss", async () => {
  const { delivery, replies, save } = delayedWrite();
  delivery.receive(frame(151));
  delivery.receive(ordinary(152));
  delivery.receive(ordinary(153));
  save.reject(new Error("no space left"));
  await new Promise<void>((resolve) => queueMicrotask(resolve));
  expect(delivery.resumePoint()).toEqual(start.resume);
  expect(replies).toEqual(["_INBOX.gap.151 nak", "_INBOX.gap.152 nak", "_INBOX.gap.153 nak"]);
});

test("a pending gap write counts as work until the reply or close", async () => {
  const { delivery, save } = delayedWrite();
  delivery.receive(frame(151));
  expect(delivery.unsettled()).toBe(1);
  delivery.close();
  expect(delivery.unsettled()).toBe(0);
  save.resolve();
  await new Promise<void>((resolve) => queueMicrotask(resolve));
  expect(delivery.unsettled()).toBe(0);
});

test("a registration that replaces the stream while saving cannot switch back on a buffered frame", async () => {
  const { delivery, replies, save } = delayedWrite();
  delivery.receive(frame(151));
  delivery.receive(ordinary(152));
  delivery.registration();
  delivery.answered({
    mode: "consumer",
    subject: deliverSubject(SESSION),
    stream_id: "new-stream",
    gap: false,
    consumer_start: 5,
  });
  save.resolve();
  await new Promise<void>((resolve) => queueMicrotask(resolve));
  expect(delivery.resumePoint()).toEqual({ stream_id: "new-stream", seq: 4 });
  expect(replies).toEqual(["_INBOX.gap.151 nak", "_INBOX.gap.152 nak"]);
});

for (const seq of [151, 152]) {
  test(`a failed gap save still prevents receipt of an unmarked frame at ${seq}`, async () => {
    const { delivery, save, replies } = delayedWrite();
    delivery.receive(frame(151));
    save.reject(new Error("write refused"));
    await new Promise<void>((resolve) => queueMicrotask(resolve));
    delivery.receive(ordinary(seq));
    await new Promise<void>((resolve) => queueMicrotask(resolve));
    expect(replies).toEqual(["_INBOX.gap.151 nak", `_INBOX.gap.${seq} nak`]);
    expect(delivery.resumePoint()).toEqual(start.resume);
  });
}

test("an unmarked retry saves the original notice before receipt after storage recovers", () => {
  const replies: string[] = [];
  const positions: ConsumerDeliverySnapshot[] = [];
  let writable = false;
  const delivery = createConsumerDelivery({
    sessionID: SESSION,
    ledger: { delivered: () => true, liveFailed: async () => false },
    host: { gap: writing, deliver: (entry) => entry.done(), log: () => undefined },
    publish: (_, body) => replies.push(`${body} ${positions.length}`),
    persist: (next) => {
      if (!writable) return false;
      positions.push(structuredClone(next));
      return true;
    },
    now: () => AT,
  });
  delivery.restore(start);
  delivery.receive(frame(151));
  writable = true;
  delivery.receive(ordinary(151));
  expect(replies).toEqual(["nak 0", "received 1", "done 1"]);
  expect(positions[0]?.waiting_gap).toEqual({
    id: "retention-gap:stream-gap:150",
    stream: STREAM,
    floor: 150,
  });
  expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 151 });
  delivery.receive(ordinary(152));
  expect(replies.slice(-2)).toEqual(["received 1", "done 1"]);
});

test("a later message cannot move the cursor past a refused gap frame until its redelivery", () => {
  const replies: string[] = [];
  let writable = false;
  const delivery = createConsumerDelivery({
    sessionID: SESSION,
    ledger: { delivered: () => true, liveFailed: async () => false },
    host: { gap: writing, deliver: (entry) => entry.done(), log: () => undefined },
    publish: (reply, body) => replies.push(`${reply} ${body}`),
    persist: () => writable,
    now: () => AT,
  });
  delivery.restore(start);
  delivery.receive(frame(151));
  writable = true;
  delivery.receive(ordinary(152));
  expect(delivery.registration().resume?.seq).toBeLessThan(151);
  delivery.receive(ordinary(151));
  expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 152 });
  expect(replies.filter((line) => line.endsWith(" done"))).toEqual([
    "_INBOX.gap.152 done",
    "_INBOX.gap.151 done",
  ]);
});
