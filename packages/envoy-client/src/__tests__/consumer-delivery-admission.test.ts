import { expect, test } from "bun:test";
import { settled as waitSettled } from "@legion/test-fixtures/wait";
import {
  type ConsumerDeliveryOptions,
  type ConsumerFrame,
  createConsumerDelivery,
} from "../consumer-delivery";
import type { RelayMessage } from "../relay-frame";
import { AGENT, SESSION } from "./consumer-session";

const T0 = Date.parse("2026-10-27T05:00:00Z");

type Published = Parameters<ConsumerDeliveryOptions["publish"]>[1];

function relay(seq: number, options: { delivered?: number; reply?: string } = {}): RelayMessage {
  const delivered = options.delivered ?? 1;
  const headers: Record<string, string> = {
    "Envoy-Subject": AGENT,
    "Envoy-Stream-Seq": String(seq),
    "Envoy-Stream-Id": "stream-1",
    "Envoy-Delivered": String(delivered),
    "Envoy-Stored-At": new Date(T0 + seq * 1000).toISOString(),
  };
  return {
    data: new TextEncoder().encode(JSON.stringify({ event_id: `evt-${seq}`, source: "agent" })),
    headers: { get: (name) => headers[name] ?? "" },
    reply: options.reply ?? `_INBOX.${seq}.${delivered}`,
  };
}

function probe(reply: string): RelayMessage {
  return {
    data: new Uint8Array(),
    headers: { get: (name) => (name === "Envoy-Probe" ? "1" : "") },
    reply,
  };
}

function setup(options: { readonly dedupe?: boolean } = {}) {
  const clock = { now: T0 };
  const replies: Array<readonly [string, Published]> = [];
  const handed: ConsumerFrame[] = [];
  const running: Promise<void>[] = [];
  const written = new Set<string>();
  const counts = { withheld: 0 };
  const state = {
    deliver: (frame: ConsumerFrame): void | Promise<void> => frame.done(),
  };
  const delivery = createConsumerDelivery({
    sessionID: SESSION,
    host: {
      deliver(frame) {
        handed.push(frame);
        if (options.dedupe === true) written.add(JSON.parse(frame.data).event_id);
        const result = state.deliver(frame);
        if (result instanceof Promise) running.push(result);
        return result;
      },
      gap: () => undefined,
      withheld: () => {
        counts.withheld += 1;
      },
      log: () => undefined,
    },
    publish: (reply, body) => {
      replies.push([reply, body]);
    },
    ledger: {
      delivered: (identity) => written.has(identity.event_id ?? ""),
      liveFailed: async () => true,
    },
    persist: () => true,
    now: () => clock.now,
    monotonic: () => clock.now,
    every: () => () => undefined,
  });
  const settled = async () => {
    let seen: number;
    do {
      seen = running.length;
      await waitSettled("pending consumer deliveries to finish", Promise.allSettled(running));
      await Promise.resolve();
    } while (running.length !== seen);
  };
  const to = (reply: string) => replies.filter(([at]) => at === reply).map(([, body]) => body);
  const seqs = () => handed.map((frame) => frame.streamSeq);
  return { delivery, replies, handed, state, counts, settled, to, seqs };
}

test("a frame that arrives while the delivery holds gets no reply and does not reach the host", () => {
  const { delivery, replies, seqs, counts } = setup();
  delivery.hold();
  delivery.receive(relay(1));
  delivery.receive(relay(2));
  expect(replies).toEqual([]);
  expect(seqs()).toEqual([]);
  expect(delivery.unsettled()).toBe(0);
  expect(counts.withheld).toBe(2);
});

test("a frame taken before the hold still settles during it, and a queued one waits for resume", async () => {
  const { delivery, state, settled, to, seqs } = setup();
  const first = Promise.withResolvers<void>();
  state.deliver = async (frame) => {
    if (frame.streamSeq === 1) await first.promise;
    frame.done();
  };
  delivery.receive(relay(1));
  delivery.receive(relay(2));
  expect(to("_INBOX.1.1")).toEqual(["received"]);
  expect(to("_INBOX.2.1")).toEqual(["received"]);
  expect(delivery.unsettled()).toBe(2);
  delivery.hold();
  first.resolve();
  await settled();
  expect(to("_INBOX.1.1")).toEqual(["received", "done"]);
  expect(seqs()).toEqual([1]);
  expect(to("_INBOX.2.1")).toEqual(["received"]);
  expect(delivery.unsettled()).toBe(1);
  delivery.resume();
  await settled();
  expect(seqs()).toEqual([1, 2]);
  expect(to("_INBOX.2.1")).toEqual(["received", "done"]);
  expect(delivery.unsettled()).toBe(0);
});

test("resume takes the withheld frames in arrival order and hands a resent copy to the host once", async () => {
  const { delivery, state, settled, to, seqs } = setup();
  const wait = Promise.withResolvers<void>();
  state.deliver = async (frame) => {
    await wait.promise;
    frame.done();
  };
  delivery.hold();
  delivery.receive(relay(2));
  delivery.receive(relay(1));
  delivery.receive(relay(2, { delivered: 2 }));
  delivery.resume();
  expect(seqs()).toEqual([2]);
  wait.resolve();
  await settled();
  expect(seqs()).toEqual([2, 1]);
  expect(to("_INBOX.2.1")).toEqual(["received", "done"]);
  expect(to("_INBOX.2.2")).toEqual(["received", "done"]);
  expect(to("_INBOX.1.1")).toEqual(["received", "done"]);
});

test("a copy withheld after its first was written is settled at resume without a second hand-off", () => {
  const { delivery, to, seqs } = setup({ dedupe: true });
  delivery.hold();
  delivery.receive(relay(1));
  delivery.receive(relay(1, { delivered: 2 }));
  delivery.resume();
  expect(seqs()).toEqual([1]);
  expect(to("_INBOX.1.1")).toEqual(["received", "done"]);
  expect(to("_INBOX.1.2")).toEqual(["received", "done"]);
});

test("a copy of a frame already taken is withheld without a notice; a new frame gives one", () => {
  const { delivery, state, counts, replies } = setup();
  state.deliver = () => new Promise<void>(() => undefined);
  delivery.receive(relay(1));
  delivery.hold();
  delivery.receive(relay(1, { delivered: 2 }));
  expect(counts.withheld).toBe(0);
  const undecodable: RelayMessage = {
    data: new Uint8Array(),
    headers: { get: () => "" },
    reply: "_INBOX.bad",
  };
  delivery.receive(undecodable);
  expect(counts.withheld).toBe(0);
  delivery.receive(relay(2));
  expect(counts.withheld).toBe(1);
  expect(replies.map(([to]) => to)).toEqual(["_INBOX.1.1"]);
});

test("a probe is answered while the delivery holds", () => {
  const { delivery, replies } = setup();
  delivery.hold();
  delivery.receive(probe("_INBOX.probe"));
  expect(replies).toEqual([["_INBOX.probe", "done"]]);
});

test("close drops the withheld frames without a reply, so the stream keeps them", () => {
  const { delivery, replies, seqs } = setup();
  delivery.hold();
  delivery.receive(relay(1));
  delivery.close();
  delivery.resume();
  expect(replies).toEqual([]);
  expect(seqs()).toEqual([]);
});
