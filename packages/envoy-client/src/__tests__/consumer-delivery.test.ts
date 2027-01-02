import { describe, expect, spyOn, test } from "bun:test";
import { settled as waitSettled } from "@legion/test-fixtures/wait";
import { decode } from "@toon-format/toon";
import namedOnlyFollow from "../../../contracts/fixtures/github-named-only-follow.json";
import {
  type ConsumerDeliveryOptions,
  type ConsumerDeliverySnapshot,
  type ConsumerFrame,
  type ConsumerGapNotice,
  createConsumerDelivery,
  DELIVER_SUBJECT_PREFIX,
  deliverSubject,
  RELAY_PROGRESS_INTERVAL_MS,
} from "../consumer-delivery";
import { INBOUND_CARD_MAX_BYTES, renderInbound } from "../delivery";
import { createDeliveryLedger, type DeliveryLedger, type LedgerSnapshot } from "../delivery-ledger";
import { FOLLOW_CLOCK_ALLOWANCE_MS } from "../host/follows";
import { InvalidRecordError } from "../host/records";
import { decodeRelayFrame, RelayHeader, type RelayMessage } from "../relay-frame";
import type { DeliveryAnswer } from "../transport";
import { AGENT, SESSION } from "./consumer-session";
import { objectChainPastTheEncoder } from "./deep-json";

interface Deferred<T> {
  readonly promise: Promise<T>;
  resolve(value: T): void;
  reject(reason: unknown): void;
}
function deferred<T = void>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (reason: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const ISSUE_TOPIC = "notifications.dispatch.issue.INFRA-1.>";
const ISSUE = "notifications.dispatch.issue.INFRA-1.comment";
const STREAM = "stream-1";
const T0 = Date.parse("2026-10-27T05:00:00Z");
const MINUTE = 60_000;

interface RelayInput {
  readonly seq: number;
  readonly subject?: string;
  readonly delivered?: number;
  readonly storedAt?: number;
  readonly gap?: boolean;
  readonly streamID?: string;
  readonly eventID?: string;
  readonly reply?: string;
  readonly firstHandlingEpoch?: string;
  readonly firstHandlingReply?: string | undefined;
  readonly payload?: string;
}

function relay(input: RelayInput): RelayMessage {
  const headers: Record<string, string> = {
    "Envoy-Subject": input.subject ?? AGENT,
    "Envoy-Stream-Seq": String(input.seq),
    "Envoy-Stream-Id": input.streamID ?? STREAM,
    "Envoy-Delivered": String(input.delivered ?? 1),
    "Envoy-Stored-At": new Date(input.storedAt ?? T0 + MINUTE).toISOString(),
    ...(input.gap === true ? { "Envoy-Gap": "true" } : {}),
    ...(input.firstHandlingEpoch === undefined
      ? {}
      : { "Envoy-First-Handling": input.firstHandlingEpoch }),
    ...(input.firstHandlingReply === undefined
      ? {}
      : { "Envoy-First-Handling-Reply": input.firstHandlingReply }),
  };
  return {
    data: new TextEncoder().encode(
      input.payload ??
        JSON.stringify({
          event_id: input.eventID ?? `evt-${input.seq}`,
          source: "agent",
        })
    ),
    headers: { get: (name) => headers[name] ?? "" },
    reply: input.reply ?? `_INBOX.${input.seq}.${input.delivered ?? 1}`,
  };
}

function fakeTimers(clock: { now: number }) {
  const running = new Set<{
    readonly ms: number;
    next: number;
    readonly run: () => void;
  }>();
  return {
    every(ms: number, run: () => void) {
      const timer = { ms, next: clock.now + ms, run };
      running.add(timer);
      return () => running.delete(timer);
    },
    advance(ms: number) {
      const until = clock.now + ms;
      for (;;) {
        const due = [...running]
          .filter((timer) => timer.next <= until)
          .sort((a, b) => a.next - b.next)[0];
        if (due === undefined) break;
        clock.now = due.next;
        due.next += due.ms;
        due.run();
      }
      clock.now = until;
    },
  };
}

function deliveryLedger(clock: { now: number }, written: { snapshot?: LedgerSnapshot } = {}) {
  return createDeliveryLedger({
    host: {
      sessionID: () => SESSION,
      followedSubjects: () => [AGENT],
      showFailureNotice: async () => undefined,
      failureNoticeFailed: () => undefined,
      log: () => undefined,
      write(change) {
        written.snapshot = change.snapshot();
      },
    },
    now: () => clock.now,
  });
}

type Published = Parameters<ConsumerDeliveryOptions["publish"]>[1];

function setup(
  options: {
    readonly clock?: { now: number };
    readonly monotonic?: () => number;
    readonly ledger?: Pick<DeliveryLedger, "delivered">;
    readonly render?: ConsumerDeliveryOptions["render"];
    readonly refusePublish?: (body: Published) => boolean;
    readonly refuseLog?: (message: string) => boolean;
  } = {}
) {
  const clock = options.clock ?? { now: T0 };
  const timers = fakeTimers(clock);
  const replies: Array<readonly [string, Published]> = [];
  const handed: ConsumerFrame[] = [];
  const running: Promise<void>[] = [];
  const gaps: ConsumerGapNotice[] = [];
  const failed: Array<{ readonly session: string; readonly eventID: string | undefined }> = [];
  const notices: Promise<unknown>[] = [];
  const notice = { told: true, rejectWith: undefined as Error | undefined };
  const logs: string[] = [];
  const persisted: ConsumerDeliverySnapshot[] = [];
  const state = {
    deliver: (_frame: ConsumerFrame): void | Promise<void> => undefined,
    gap: (_notice: ConsumerGapNotice): void | Promise<void> | "stored" => undefined,
  };
  const config: ConsumerDeliveryOptions = {
    sessionID: SESSION,
    host: {
      deliver(frame) {
        handed.push(frame);
        const result = state.deliver(frame);
        if (result instanceof Promise) running.push(result);
        return result;
      },
      gap: (notice) => {
        gaps.push(notice);
        return state.gap(notice);
      },
      log: (message) => {
        if (options.refuseLog?.(message) === true) throw new Error("the host's log refused it");
        logs.push(message);
      },
    },
    publish: (reply, body) => {
      if (options.refusePublish?.(body) === true) throw new Error("NATS refused the publish");
      replies.push([reply, body]);
    },
    ledger: {
      delivered: (identity) => options.ledger?.delivered(identity) ?? false,
      liveFailed: (session, envelope) => {
        failed.push({ session, eventID: envelope.event_id });
        const answer = (async () => {
          if (notice.rejectWith !== undefined) throw notice.rejectWith;
          return notice.told;
        })();
        notices.push(answer.catch(() => undefined));
        return answer;
      },
    },
    persist: (snapshot) => {
      persisted.push(snapshot);
      return true;
    },
    now: () => clock.now,
    monotonic: options.monotonic ?? (() => clock.now),
    every: timers.every,
    ...(options.render === undefined ? {} : { render: options.render }),
  };
  const delivery = createConsumerDelivery(config);
  const settled = async () => {
    let seen: number;
    do {
      seen = running.length + notices.length;
      await waitSettled(
        "pending consumer deliveries and notices to finish",
        Promise.allSettled([...running, ...notices])
      );
      await Promise.resolve();
    } while (running.length + notices.length !== seen);
  };
  return {
    clock,
    timers,
    replies,
    handed,
    gaps,
    failed,
    notice,
    logs,
    state,
    delivery,
    settled,
    persisted,
  };
}

const seqs = (frames: readonly ConsumerFrame[]) => frames.map((frame) => frame.streamSeq);
const repliesTo = (replies: ReadonlyArray<readonly [string, Published]>, reply: string) =>
  replies.filter(([to]) => to === reply).map(([, body]) => body);

const CLAIM_PREFIX = `_INBOX.relay.${SESSION}`;
const CLAIM_TOKEN = "BCDEFGHIJKLMNOPQRSTUVWXYZA";
const CLAIM_SUBJECT = `${CLAIM_PREFIX}.first.${CLAIM_TOKEN}`;

test("first handling is claimed on the publication subject, not the frame acknowledgement", () => {
  const { delivery, replies, state } = setup();
  const reply = `${CLAIM_PREFIX}.${CLAIM_TOKEN}.ABCDEFGHIJKLMNOPQRSTUVWXYZ`;
  let token: string | undefined;
  let key: string | undefined;
  let claimedTwice = false;
  state.deliver = (frame) => {
    ({ token, key } = frame.claimFirstHandling?.() ?? {});
    claimedTwice = frame.claimFirstHandling?.() !== undefined;
    frame.done();
  };
  delivery.receive(
    relay({
      seq: 1,
      reply,
      firstHandlingEpoch: delivery.epoch().id,
      firstHandlingReply: CLAIM_SUBJECT,
    })
  );
  expect(token).toBe(CLAIM_TOKEN);
  expect(key).toMatch(/^[0-9a-f-]{36}$/);
  expect(claimedTwice).toBe(false);
  expect(replies).toEqual([
    [CLAIM_SUBJECT, `first:v1:${key}`],
    [reply, "received"],
    [reply, "done"],
  ]);
});

test.each([
  undefined,
  "_INBOX.relay.ses_other.first.BCDEFGHIJKLMNOPQRSTUVWXYZA",
  `${CLAIM_PREFIX}.first.ABCDEFGHIJKLMNOPQRSTUVWXYZ`,
])("does not claim first handling with proof subject %s", (firstHandlingReply) => {
  const { delivery, replies, state } = setup();
  const reply = `${CLAIM_PREFIX}.${CLAIM_TOKEN}.ABCDEFGHIJKLMNOPQRSTUVWXYZ`;
  let offered = false;
  state.deliver = (frame) => {
    offered = frame.claimFirstHandling !== undefined;
    frame.done();
  };
  delivery.receive(
    relay({
      seq: 1,
      reply,
      firstHandlingEpoch: delivery.epoch().id,
      firstHandlingReply,
    })
  );
  expect(offered).toBe(false);
  expect(repliesTo(replies, reply)).toEqual(["received", "done"]);
});

test("a queued frame keeps one proof when its acknowledgement is replaced", async () => {
  const { delivery, handed, replies, state, settled } = setup();
  const { promise, resolve } = deferred();
  const firstReply = `${CLAIM_PREFIX}.${CLAIM_TOKEN}.ABCDEFGHIJKLMNOPQRSTUVWXYZ`;
  const nextReply = `${CLAIM_PREFIX}.${CLAIM_TOKEN}.CDEFGHIJKLMNOPQRSTUVWXYZAB`;
  const proof = {
    firstHandlingEpoch: delivery.epoch().id,
    firstHandlingReply: CLAIM_SUBJECT,
  };
  state.deliver = (frame) => {
    if (frame.streamSeq === 1) return promise;
    frame.claimFirstHandling?.();
    frame.done();
  };
  delivery.receive(relay({ seq: 1 }));
  delivery.receive(relay({ seq: 2, reply: firstReply, ...proof }));
  delivery.receive(relay({ seq: 2, reply: nextReply, ...proof, delivered: 2 }));
  delivery.receive(relay({ seq: 2, reply: firstReply, ...proof }));
  const mismatchedReply = `${CLAIM_PREFIX}.${CLAIM_TOKEN}.DEFGHIJKLMNOPQRSTUVWXYZABC`;
  delivery.receive(
    relay({
      seq: 2,
      reply: mismatchedReply,
      ...proof,
      storedAt: T0 + 2 * MINUTE,
    })
  );
  expect(seqs(handed)).toEqual([1]);
  resolve();
  await settled();
  expect(seqs(handed)).toEqual([1, 2]);
  expect(repliesTo(replies, CLAIM_SUBJECT)).toEqual([expect.stringMatching(/^first:v1:/)]);
  expect(repliesTo(replies, nextReply)).toEqual(["received", "done"]);
  expect(repliesTo(replies, firstReply)).toEqual(["done"]);
  expect(repliesTo(replies, mismatchedReply)).toEqual(["received", "done"]);
});

test("a Send held across a listener restart is claimed at the new listener's offer", async () => {
  const { delivery, replies, state, settled } = setup();
  const { promise, resolve } = Promise.withResolvers<void>();
  const nextToken = "CDEFGHIJKLMNOPQRSTUVWXYZAB";
  const nextClaim = `${CLAIM_PREFIX}.first.${nextToken}`;
  const oldReply = `${CLAIM_PREFIX}.${CLAIM_TOKEN}.ABCDEFGHIJKLMNOPQRSTUVWXYZ`;
  const nextReply = `${CLAIM_PREFIX}.${nextToken}.ABCDEFGHIJKLMNOPQRSTUVWXYZ`;
  const firstHandlingEpoch = delivery.epoch().id;
  let token: string | undefined;
  state.deliver = async (frame) => {
    await promise;
    token = frame.claimFirstHandling?.()?.token;
    frame.done();
  };
  const offer = { firstHandlingEpoch, seq: 1 };
  delivery.receive(relay({ ...offer, reply: oldReply, firstHandlingReply: CLAIM_SUBJECT }));
  const restarted = { ...offer, reply: nextReply, firstHandlingReply: nextClaim, delivered: 2 };
  delivery.receive(relay(restarted));
  expect(replies).toEqual([]);
  resolve();
  await settled();
  expect(token).toBe(nextToken);
  expect(repliesTo(replies, nextClaim)).toEqual([expect.stringMatching(/^first:v1:/)]);
  expect(repliesTo(replies, CLAIM_SUBJECT)).toEqual([]);
  expect(repliesTo(replies, nextReply)).toEqual(["received", "done"]);
  expect(repliesTo(replies, oldReply)).toEqual(["done"]);
});

test("the new listener's repeated offer takes a held Send back from the stopped listener's late frame", async () => {
  const { delivery, replies, state, settled } = setup();
  const { promise, resolve } = Promise.withResolvers<void>();
  const nextToken = "CDEFGHIJKLMNOPQRSTUVWXYZAB";
  const nextClaim = `${CLAIM_PREFIX}.first.${nextToken}`;
  const firstHandlingEpoch = delivery.epoch().id;
  state.deliver = async (frame) => {
    await promise;
    frame.claimFirstHandling?.();
    frame.done();
  };
  const offer = { firstHandlingEpoch, seq: 1 };
  const reply = `${CLAIM_PREFIX}.${nextToken}.ABCDEFGHIJKLMNOPQRSTUVWXYZ`;
  const live = { ...offer, reply, firstHandlingReply: nextClaim };
  const late = `${CLAIM_PREFIX}.${CLAIM_TOKEN}.ABCDEFGHIJKLMNOPQRSTUVWXYZ`;
  delivery.receive(relay(live));
  delivery.receive(relay({ ...offer, reply: late, firstHandlingReply: CLAIM_SUBJECT }));
  delivery.receive(relay(live));
  resolve();
  await settled();
  expect(repliesTo(replies, nextClaim)).toEqual([expect.stringMatching(/^first:v1:/)]);
  expect(repliesTo(replies, CLAIM_SUBJECT)).toEqual([]);
  expect(repliesTo(replies, reply)).toEqual(["received", "done"]);
  expect(repliesTo(replies, late)).toEqual(["done"]);
});

test("a live host can claim its unhandled Send after reconnecting", () => {
  const { delivery, replies, state } = setup();
  const firstHandlingEpoch = delivery.epoch().id;
  expect(delivery.beginEpoch().id).not.toBe(firstHandlingEpoch);
  const reply = `${CLAIM_PREFIX}.${CLAIM_TOKEN}.ABCDEFGHIJKLMNOPQRSTUVWXYZ`;
  const proof = { firstHandlingEpoch, firstHandlingReply: CLAIM_SUBJECT };
  state.deliver = (frame) => {
    frame.claimFirstHandling?.();
    frame.done();
  };
  delivery.receive(relay({ seq: 1, reply, ...proof, delivered: 2 }));
  expect(repliesTo(replies, CLAIM_SUBJECT)).toEqual([expect.stringMatching(/^first:v1:/)]);
  expect(repliesTo(replies, reply)).toEqual(["received", "done"]);
  delivery.beginEpoch();
  const replay = `${CLAIM_PREFIX}.${CLAIM_TOKEN}.CDEFGHIJKLMNOPQRSTUVWXYZAB`;
  delivery.receive(relay({ seq: 1, reply: replay, ...proof, delivered: 3 }));
  expect(repliesTo(replies, replay)).toEqual(["received", "done"]);
  expect(repliesTo(replies, CLAIM_SUBJECT)).toHaveLength(1);
});

test("a legacy frame and the replay of its card cannot claim first handling", () => {
  const { delivery, replies, state } = setup();
  const legacy = `${CLAIM_PREFIX}.ABCDEFGHIJKLMNOPQRSTUVWXYZ`;
  const replay = `${CLAIM_PREFIX}.${CLAIM_TOKEN}.ABCDEFGHIJKLMNOPQRSTUVWXYZ`;
  state.deliver = (frame) => {
    frame.done();
  };
  const epoch = delivery.epoch().id;
  delivery.receive(relay({ seq: 1, reply: legacy }));
  delivery.receive(
    relay({
      seq: 1,
      reply: replay,
      firstHandlingEpoch: epoch,
      firstHandlingReply: CLAIM_SUBJECT,
    })
  );
  expect(repliesTo(replies, CLAIM_SUBJECT)).toEqual([]);
  expect(replies.map(([, body]) => body)).toEqual(["received", "done", "received", "done"]);
});

test("a new host for the same session cannot claim the old host's enrolled Send", () => {
  const old = setup().delivery;
  const { delivery, replies, state } = setup();
  const reply = `${CLAIM_PREFIX}.${CLAIM_TOKEN}.ABCDEFGHIJKLMNOPQRSTUVWXYZ`;
  state.deliver = (frame) => {
    frame.claimFirstHandling?.();
    frame.done();
  };
  delivery.receive(
    relay({
      seq: 1,
      reply,
      firstHandlingEpoch: old.epoch().id,
      firstHandlingReply: CLAIM_SUBJECT,
    })
  );
  expect(repliesTo(replies, CLAIM_SUBJECT)).toEqual([]);
  expect(repliesTo(replies, reply)).toEqual(["received", "done"]);
});

describe("relay frames", () => {
  test("the relay subject is the session's deliver subject", () => {
    expect(deliverSubject(SESSION)).toBe("notifications.envoy.deliver.ses_a");
    expect(DELIVER_SUBJECT_PREFIX).toBe("notifications.envoy.deliver.");
    expect(setup().delivery.subject).toBe("notifications.envoy.deliver.ses_a");
  });

  test("decodes every header, a nanosecond stored time included", () => {
    const headers: Record<string, string> = {
      "Envoy-Subject": ISSUE,
      "Envoy-Stream-Seq": "42",
      "Envoy-Stream-Id": STREAM,
      "Envoy-Delivered": "3",
      "Envoy-Stored-At": "2026-10-27T05:00:01.123456789Z",
      "Envoy-Gap": "true",
    };
    const decoded = decodeRelayFrame({
      data: "{}",
      headers: { get: (name) => headers[name] ?? "" },
      reply: "_INBOX.x",
    });

    expect(decoded).toEqual({
      frame: {
        subject: ISSUE,
        streamSeq: 42,
        streamID: STREAM,
        delivered: 3,
        storedAt: "2026-10-27T05:00:01.123456789Z",
        storedAtMs: Date.parse("2026-10-27T05:00:01.123Z"),
        gap: true,
        data: "{}",
        reply: "_INBOX.x",
      },
    });
  });

  test("a damaged identity of a loss leaves the message and a loss without a key", () => {
    const decode = (extra: Record<string, string>) => {
      const headers: Record<string, string> = {
        "Envoy-Subject": ISSUE,
        "Envoy-Stream-Seq": "42",
        "Envoy-Stream-Id": STREAM,
        "Envoy-Delivered": "1",
        "Envoy-Stored-At": "2026-10-27T05:00:01Z",
        ...extra,
      };
      return decodeRelayFrame({
        data: "{}",
        headers: { get: (name) => headers[name] ?? "" },
        reply: "_INBOX.gap-key",
      });
    };
    const keyed = {
      "Envoy-Gap": "true",
      "Envoy-Gap-Stream-Id": "lost-stream",
      "Envoy-Gap-Stream-Seq": "12",
    };
    expect(decode(keyed)).toMatchObject({
      frame: { gap: true, gapKey: { stream_id: "lost-stream", sequence: 12 } },
    });
    for (const damaged of [
      { ...keyed, "Envoy-Gap-Stream-Id": "" },
      { ...keyed, "Envoy-Gap-Stream-Seq": "" },
      { ...keyed, "Envoy-Gap-Stream-Seq": "0" },
      { ...keyed, "Envoy-Gap-Stream-Seq": "-1" },
      { ...keyed, "Envoy-Gap-Stream-Seq": "1.5" },
      { ...keyed, "Envoy-Gap-Stream-Seq": "9007199254740992" },
      { ...keyed, "Envoy-Gap": "false" },
    ]) {
      const decoded = decode(damaged);
      expect(decoded).toMatchObject({ frame: { gap: true, data: "{}" } });
      expect(decoded).not.toHaveProperty("frame.gapKey");
    }
    expect(decode({ "Envoy-Gap": "true" })).toMatchObject({
      frame: { gap: true },
    });
  });

  test("a frame that cannot decode is answered done and never handed over", () => {
    const { delivery, replies, handed, logs } = setup();
    delivery.receive({
      data: "{}",
      headers: { get: () => "" },
      reply: "_INBOX.bad",
    });

    expect(replies).toEqual([["_INBOX.bad", "done"]]);
    expect(handed).toEqual([]);
    expect(logs.some((line) => line.includes("undecodable"))).toBe(true);
  });

  test("a connection probe is answered done, logs nothing, reaches no host and moves no resume point", () => {
    const { delivery, replies, handed, logs, gaps, persisted } = setup();
    const probe = (reply: string | undefined): RelayMessage => ({
      data: new Uint8Array(),
      headers: { get: (name) => (name === RelayHeader.probe ? "1" : "") },
      reply,
    });
    expect(RelayHeader.probe).toBe("Envoy-Probe");

    delivery.receive(probe("_INBOX.probe.1"));
    expect(replies).toEqual([["_INBOX.probe.1", "done"]]);
    expect(delivery.resumePoint()).toBeUndefined();
    expect(persisted).toEqual([]);

    delivery.receive(relay({ seq: 7 }));
    handed[0]?.done();
    const point = delivery.resumePoint();
    const writes = persisted.length;
    const answered = replies.length;
    const logged = logs.length;
    delivery.receive(probe("_INBOX.probe.2"));
    delivery.receive(probe(undefined));

    expect(replies.slice(answered)).toEqual([["_INBOX.probe.2", "done"]]);
    expect(handed).toHaveLength(1);
    expect(delivery.resumePoint()).toEqual(point);
    expect(point).toEqual({ stream_id: STREAM, seq: 7 });
    expect(persisted).toHaveLength(writes);
    expect(gaps).toEqual([]);
    expect(logs).toHaveLength(logged);
    expect(logs.some((line) => line.includes("undecodable"))).toBe(false);
  });
});

describe("replies", () => {
  test("received goes out before the host works on the frame", () => {
    const { delivery, replies, state } = setup();
    const seen: Array<ReadonlyArray<readonly [string, Published]>> = [];
    state.deliver = () => {
      seen.push([...replies]);
    };

    delivery.receive(relay({ seq: 1, reply: "_INBOX.1" }));

    expect(seen).toEqual([[["_INBOX.1", "received"]]]);
  });

  test("progress every 20 s while held, done after the write, and nothing after", () => {
    const { delivery, replies, handed, timers } = setup();
    delivery.receive(relay({ seq: 1, reply: "_INBOX.1" }));

    timers.advance(RELAY_PROGRESS_INTERVAL_MS - 1);
    expect(repliesTo(replies, "_INBOX.1")).toEqual(["received"]);
    timers.advance(1);
    timers.advance(RELAY_PROGRESS_INTERVAL_MS);
    handed[0]?.done();
    handed[0]?.done();
    handed[0]?.nak();
    timers.advance(5 * RELAY_PROGRESS_INTERVAL_MS);

    expect(repliesTo(replies, "_INBOX.1")).toEqual(["received", "progress", "progress", "done"]);
  });

  test("nak once, and no reply after it", () => {
    const { delivery, replies, handed, timers } = setup();
    delivery.receive(relay({ seq: 1, reply: "_INBOX.1" }));

    handed[0]?.nak();
    handed[0]?.done();
    timers.advance(3 * RELAY_PROGRESS_INTERVAL_MS);

    expect(repliesTo(replies, "_INBOX.1")).toEqual(["received", "refused:other", "nak"]);
  });

  test("a frame the host throws on comes again, until its third failure gives up", async () => {
    const { delivery, logs, replies, failed, state, settled } = setup();
    state.deliver = () => Promise.reject(new Error("render failed"));

    delivery.receive(relay({ seq: 1, reply: "_INBOX.a" }));
    await settled();
    delivery.receive(relay({ seq: 1, delivered: 2, reply: "_INBOX.b" }));
    await settled();
    delivery.receive(relay({ seq: 1, delivered: 3, reply: "_INBOX.c" }));
    await settled();

    expect(repliesTo(replies, "_INBOX.a")).toEqual(["received", "refused:busy", "nak"]);
    expect(repliesTo(replies, "_INBOX.b")).toEqual(["received", "refused:busy", "nak"]);
    expect(repliesTo(replies, "_INBOX.c")).toEqual(["received", "done"]);
    expect(failed).toEqual([{ session: SESSION, eventID: "evt-1" }]);
    expect(logs).toEqual([
      "consumer delivery: frame 1 failed; it comes again",
      "consumer delivery: frame 1 failed; it comes again",
      "consumer delivery: frame 1 failed and does not come again; its session gets the notice",
    ]);
  });

  test("a frame that fits no record ends at once with one line, and the next one is delivered", async () => {
    const { delivery, handed, logs, replies, failed, state, settled } = setup();
    state.deliver = () => Promise.reject(new InvalidRecordError("Invalid owed host record"));
    delivery.receive(relay({ seq: 1, reply: "_INBOX.a" }));
    await settled();
    state.deliver = () => undefined;
    delivery.receive(relay({ seq: 2, reply: "_INBOX.b" }));

    expect(repliesTo(replies, "_INBOX.a")).toEqual(["received", "done"]);
    expect(failed).toEqual([]);
    expect(logs).toEqual(["consumer delivery: frame 1 fits no record, so it ends here"]);
    expect(handed.at(-1)?.streamSeq).toBe(2);
  });

  test("counts this host's own failures, not the deliveries the server has made", async () => {
    const { delivery, logs, replies, failed, state, settled } = setup();
    state.deliver = () => Promise.reject(new Error("render failed"));

    delivery.receive(relay({ seq: 1, delivered: 7, reply: "_INBOX.back-1" }));
    await settled();
    delivery.receive(relay({ seq: 1, delivered: 8, reply: "_INBOX.back-2" }));
    await settled();

    expect(failed).toEqual([]);
    expect(repliesTo(replies, "_INBOX.back-1")).toEqual(["received", "refused:busy", "nak"]);
    expect(repliesTo(replies, "_INBOX.back-2")).toEqual(["received", "refused:busy", "nak"]);
    expect(logs).toEqual([
      "consumer delivery: frame 1 failed; it comes again",
      "consumer delivery: frame 1 failed; it comes again",
    ]);

    delivery.receive(relay({ seq: 1, delivered: 9, reply: "_INBOX.back-3" }));
    await settled();
    expect(failed).toEqual([{ session: SESSION, eventID: "evt-1" }]);
  });

  test("forgets a frame's failures once the host takes it", async () => {
    const { delivery, handed, logs, replies, state, settled } = setup();
    state.deliver = () => Promise.reject(new Error("render failed"));

    delivery.receive(relay({ seq: 1, reply: "_INBOX.try-1" }));
    await settled();
    delivery.receive(relay({ seq: 1, delivered: 2, reply: "_INBOX.try-2" }));
    await settled();

    state.deliver = () => undefined;
    delivery.receive(relay({ seq: 1, delivered: 3, reply: "_INBOX.taken" }));
    await settled();
    expect(repliesTo(replies, "_INBOX.taken")).toEqual(["received", "refusal:taken:0:0:2:busy"]);
    handed.at(-1)?.done();
    await settled();
    expect(repliesTo(replies, "_INBOX.taken")).toEqual([
      "received",
      "refusal:taken:0:0:2:busy",
      "done",
    ]);

    state.deliver = () => Promise.reject(new Error("render failed"));
    delivery.receive(relay({ seq: 1, delivered: 4, reply: "_INBOX.again" }));
    await settled();

    expect(repliesTo(replies, "_INBOX.again")).toEqual(["received", "refused:busy", "nak"]);
    expect(logs.at(-1)).toBe("consumer delivery: frame 1 failed; it comes again");
  });

  test("a give-up the ledger reported to nobody goes back to the stream rather than being acked", async () => {
    const { delivery, logs, notice, replies, failed, state, settled } = setup();
    state.deliver = () => Promise.reject(new Error("render failed"));
    notice.told = false;

    for (const [delivered, reply] of [
      [1, "_INBOX.gone-1"],
      [2, "_INBOX.gone-2"],
      [3, "_INBOX.gone"],
    ] as const) {
      delivery.receive(relay({ seq: 1, delivered, reply }));
      await settled();
    }

    expect(failed).toEqual([{ session: SESSION, eventID: "evt-1" }]);
    expect(repliesTo(replies, "_INBOX.gone")).toEqual(["received", "nak"]);
    expect(logs.slice(-2)).toEqual([
      "consumer delivery: frame 1 failed and does not come again; its session gets the notice",
      "consumer delivery: frame 1 was reported to nobody; it goes back to the stream",
    ]);

    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 0 });
  });

  test("a give-up whose frame names no envelope is dropped rather than sent again for ever", async () => {
    const { delivery, logs, replies, failed, state, settled } = setup();
    state.deliver = () => Promise.reject(new Error("render failed"));

    for (const [delivered, reply] of [
      [1, "_INBOX.bare-1"],
      [2, "_INBOX.bare-2"],
      [3, "_INBOX.bare"],
    ] as const) {
      delivery.receive(relay({ seq: 1, delivered, reply, payload: "not an envelope" }));
      await settled();
    }

    expect(failed).toEqual([]);
    expect(repliesTo(replies, "_INBOX.bare")).toEqual(["received", "done"]);
    expect(logs.at(-1)).toBe(
      "consumer delivery: frame 1 carries no envelope to report; it is dropped"
    );
  });

  test("a give-up whose render throws goes back to the stream, named as what it is", async () => {
    const { delivery, logs, replies, failed, state, settled } = setup({
      render: () => {
        throw new Error("the frame's bytes could not be read");
      },
    });
    state.deliver = () => Promise.reject(new Error("render failed"));

    for (const [delivered, reply] of [
      [1, "_INBOX.unread-1"],
      [2, "_INBOX.unread-2"],
      [3, "_INBOX.unread"],
    ] as const) {
      delivery.receive(relay({ seq: 1, delivered, reply }));
      await settled();
    }

    expect(failed).toEqual([]);
    expect(repliesTo(replies, "_INBOX.unread")).toEqual(["received", "nak"]);
    expect(logs.at(-1)).toBe(
      "consumer delivery: frame 1 could not be read to report it; it goes back to the stream"
    );
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 0 });
  });

  test("a frame whose text spells half a surrogate pair is taken, not sent again for ever", async () => {
    const { delivery, replies, state, settled } = setup();
    state.deliver = (frame) => {
      renderInbound(frame.data, SESSION, frame.subject);
      frame.done();
    };
    const payload = String.raw`{"event_id":"evt-1","source":"agent","payload":"\ud800"}`;
    const answers: Array<Published | undefined> = [];

    for (const delivered of [1, 2, 3, 4]) {
      const reply = `_INBOX.half-${delivered}`;
      delivery.receive(relay({ seq: 1, delivered, reply, payload }));
      await settled();
      answers.push(repliesTo(replies, reply).at(-1));
      if (answers.at(-1) === "done") break;
    }

    expect(answers).toEqual(["done"]);
  });

  test("a give-up whose ledger rejects goes back to the stream", async () => {
    const { delivery, logs, notice, replies, state, settled } = setup();
    state.deliver = () => Promise.reject(new Error("render failed"));
    notice.rejectWith = new Error("this host's own ledger threw");

    for (const [delivered, reply] of [
      [1, "_INBOX.reject-1"],
      [2, "_INBOX.reject-2"],
      [3, "_INBOX.reject"],
    ] as const) {
      delivery.receive(relay({ seq: 1, delivered, reply }));
      await settled();
    }

    expect(repliesTo(replies, "_INBOX.reject")).toEqual(["received", "nak"]);
    expect(logs.at(-1)).toBe(
      "consumer delivery: frame 1 could not be reported; it goes back to the stream"
    );
  });

  test("a frame already given up on goes back in silence, not once per delivery", async () => {
    const { delivery, logs, notice, replies, failed, state, settled } = setup();
    state.deliver = () => Promise.reject(new Error("render failed"));
    notice.told = false;

    for (const [delivered, reply] of [
      [1, "_INBOX.lap-1"],
      [2, "_INBOX.lap-2"],
      [3, "_INBOX.lap-3"],
    ] as const) {
      delivery.receive(relay({ seq: 1, delivered, reply }));
      await settled();
    }
    const afterTheEpisode = logs.length;

    for (const [delivered, reply] of [
      [4, "_INBOX.lap-4"],
      [5, "_INBOX.lap-5"],
    ] as const) {
      delivery.receive(relay({ seq: 1, delivered, reply }));
      await settled();
      expect(repliesTo(replies, reply)).toEqual(["received", "nak"]);
    }

    expect(failed).toEqual([{ session: SESSION, eventID: "evt-1" }]);
    expect(logs).toHaveLength(afterTheEpisode);
  });

  const takeUntilDone = async (payload: string, replyPrefix: string) => {
    const { delivery, logs, replies, state, settled } = setup();
    const shown: string[] = [];
    state.deliver = (frame) => {
      shown.push(renderInbound(frame.data, SESSION, frame.subject).content);
      frame.done();
    };
    const answers: Array<Published | undefined> = [];
    for (const delivered of [1, 2, 3, 4, 5, 6]) {
      const reply = `${replyPrefix}-${delivered}`;
      delivery.receive(relay({ seq: 1, delivered, reply, payload }));
      await settled();
      answers.push(repliesTo(replies, reply).at(-1));
      if (answers.at(-1) === "done") break;
    }
    return { answers, logs, shown };
  };

  test("a frame whose payload is nested 9,999 deep is shown as its text and taken, not sent again for ever", async () => {
    const nested = `${'{"a":'.repeat(9_999)}1${"}".repeat(9_999)}`;
    const payload = JSON.stringify({
      event_id: "evt-deep",
      source: "agent",
      payload: nested,
    });
    const { answers, logs, shown } = await takeUntilDone(payload, "_INBOX.deep");

    expect({ answers, logs, shown: shown.length }).toEqual({
      answers: ["done"],
      logs: [],
      shown: 1,
    });
    const card = decode(shown[0] ?? "") as {
      envoy: { id: string; message: unknown };
    };
    expect(card.envoy).toMatchObject({ id: "evt-deep", message: nested });
  });

  test("a frame whose payload is an array chain 9,999 deep is taken, its card under the bound", async () => {
    const { delivery, logs, replies, state, settled } = setup();
    const shown: string[] = [];
    state.deliver = (frame) => {
      shown.push(renderInbound(frame.data, SESSION, frame.subject).content);
      frame.done();
    };
    const arrays = `${"[".repeat(9_999)}${"]".repeat(9_999)}`;
    const payload = JSON.stringify({
      event_id: "evt-wide",
      source: "agent",
      payload: arrays,
    });

    delivery.receive(relay({ seq: 1, reply: "_INBOX.wide", payload }));
    await settled();

    expect({
      answers: repliesTo(replies, "_INBOX.wide"),
      logs,
      shown: shown.length,
    }).toEqual({
      answers: ["received", "done"],
      logs: [],
      shown: 1,
    });
    expect(Buffer.byteLength(shown[0] ?? "")).toBeLessThanOrEqual(INBOUND_CARD_MAX_BYTES);
    const card = decode(shown[0] ?? "") as {
      envoy: { id: string; message: unknown };
    };
    expect(card.envoy).toMatchObject({ id: "evt-wide", message: arrays });
  });

  test("a frame whose payload is nested 9,999 deep and holds half a surrogate pair alone is taken, shown as its text", async () => {
    const nested = `${'{"a":'.repeat(9_999)}"\ud800"${"}".repeat(9_999)}`;
    const payload = JSON.stringify({
      event_id: "evt-deep-half",
      source: "agent",
      payload: nested,
    });
    const { answers, logs, shown } = await takeUntilDone(payload, "_INBOX.deep-half");

    expect({ answers, logs, shown: shown.length }).toEqual({
      answers: ["done"],
      logs: [],
      shown: 1,
    });
    const card = decode(shown[0] ?? "") as {
      envoy: { id: string; message: unknown };
    };
    expect(card.envoy).toMatchObject({
      id: "evt-deep-half",
      message: nested.replace("\ud800", "\ufffd"),
    });
  });

  test("a Dispatch frame whose actor is an object chain 100,000 deep is taken, its card holding the owner and the type", async () => {
    const event = `{"issue_key":"PRIV-1","type":"comment.created","actor":{"kind":"user","id":"alice","x":${objectChainPastTheEncoder}},"payload":{}}`;
    const payload = JSON.stringify({
      event_id: "evt-deep-actor",
      source: "dispatch",
      payload: event,
    });
    const { answers, logs, shown } = await takeUntilDone(payload, "_INBOX.deep-actor");

    expect({ answers, logs, shown: shown.length }).toEqual({
      answers: ["done"],
      logs: [],
      shown: 1,
    });
    const card = decode(shown[0] ?? "") as { envoy: { dispatch: Record<string, unknown> } };
    expect(card.envoy.dispatch).toMatchObject({
      owner: "PRIV-1",
      type: "comment.created",
      actor: { kind: "user", id: "alice" },
    });
    expect(card.envoy.dispatch["actor"]).not.toHaveProperty("x");
  }, 30_000);

  test("closing the session answers nak for every unsettled frame and any later one", () => {
    const { delivery, replies } = setup();
    delivery.receive(relay({ seq: 1, reply: "_INBOX.1" }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.2" }));

    delivery.close();
    delivery.receive(relay({ seq: 3, reply: "_INBOX.3" }));

    expect(repliesTo(replies, "_INBOX.1")).toEqual([
      "received",
      "refusal:closed:0:0:2:switch",
      "refused:switch",
      "nak",
    ]);
    expect(repliesTo(replies, "_INBOX.2")).toEqual(["received", "refused:switch", "nak"]);
    expect(repliesTo(replies, "_INBOX.3")).toEqual(["nak"]);
  });
});

describe("refusal episodes", () => {
  const tookLines = (logs: readonly string[]) =>
    logs.filter((line) => line.includes("could not take frames"));
  const summaries = (replies: ReadonlyArray<readonly [string, Published]>) =>
    replies.filter(([, body]) => body.startsWith("refusal:"));

  test("a host throw below the give-up sends refused:busy before its nak, and the next frame the host places ends the episode there, before its done", async () => {
    const { delivery, handed, logs, replies, state, settled, timers } = setup();
    state.deliver = () => Promise.reject(new Error("the host is busy"));
    delivery.receive(relay({ seq: 1, reply: "_INBOX.busy-1" }));
    await settled();
    timers.advance(1_000);
    delivery.receive(relay({ seq: 1, delivered: 2, reply: "_INBOX.busy-2" }));
    await settled();
    timers.advance(2_000);
    state.deliver = () => undefined;
    delivery.receive(relay({ seq: 1, delivered: 3, reply: "_INBOX.taken" }));
    expect(repliesTo(replies, "_INBOX.taken")).toEqual([
      "received",
      "refusal:taken:3000:1000:2:busy",
    ]);
    timers.advance(500);
    handed.at(-1)?.done();

    expect(repliesTo(replies, "_INBOX.busy-1")).toEqual(["received", "refused:busy", "nak"]);
    expect(repliesTo(replies, "_INBOX.busy-2")).toEqual(["received", "refused:busy", "nak"]);
    expect(repliesTo(replies, "_INBOX.taken")).toEqual([
      "received",
      "refusal:taken:3000:1000:2:busy",
      "done",
    ]);
    expect(tookLines(logs)).toEqual([
      "consumer delivery: the host could not take frames for 3000 ms (refusals 2, classes busy, last refusal after 1000 ms, first frame 1, end taken)",
    ]);
  });

  test("a deliver whose promise resolves ends the episode then, and a release before it ends nothing", async () => {
    const { delivery, handed, replies, state, settled, timers } = setup();
    state.deliver = () => Promise.reject(new Error("the host is busy"));
    delivery.receive(relay({ seq: 1 }));
    await settled();
    const placing = deferred();
    state.deliver = () => placing.promise;
    delivery.receive(relay({ seq: 2, reply: "_INBOX.placing" }));
    timers.advance(1_000);
    handed.at(-1)?.release();
    expect(summaries(replies)).toEqual([]);
    timers.advance(1_500);
    placing.resolve();
    await settled();
    expect(repliesTo(replies, "_INBOX.placing")).toEqual([
      "received",
      "refusal:taken:2500:0:1:busy",
    ]);
    timers.advance(500);
    handed.at(-1)?.done();

    expect(repliesTo(replies, "_INBOX.placing")).toEqual([
      "received",
      "refusal:taken:2500:0:1:busy",
      "done",
    ]);
  });

  test("the host's own done ends the episode when it comes before its deliver resolves", async () => {
    const { delivery, handed, replies, state, settled, timers } = setup();
    state.deliver = () => Promise.reject(new Error("the host is busy"));
    delivery.receive(relay({ seq: 1 }));
    await settled();
    const placing = deferred();
    state.deliver = () => placing.promise;
    delivery.receive(relay({ seq: 2, reply: "_INBOX.written" }));
    timers.advance(1_500);
    handed.at(-1)?.done();
    placing.resolve();
    await settled();

    expect(repliesTo(replies, "_INBOX.written")).toEqual([
      "received",
      "refusal:taken:1500:0:1:busy",
      "done",
    ]);
  });

  test("a placed frame's later done ends no episode a later refusal opened", async () => {
    const { delivery, handed, replies, state, settled, timers } = setup();
    state.deliver = () => undefined;
    delivery.receive(relay({ seq: 1, reply: "_INBOX.placed" }));
    const placedFrame = handed.at(-1);
    state.deliver = () => Promise.reject(new Error("the host is busy"));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.refused" }));
    await settled();
    timers.advance(1_000);
    placedFrame?.done();
    expect(summaries(replies)).toEqual([]);

    timers.advance(2_000);
    state.deliver = () => undefined;
    delivery.receive(relay({ seq: 2, delivered: 2, reply: "_INBOX.taken" }));

    expect(repliesTo(replies, "_INBOX.placed")).toEqual(["received", "done"]);
    expect(summaries(replies)).toEqual([["_INBOX.taken", "refusal:taken:3000:0:1:busy"]]);
  });

  test("the give-up's own done ends nothing and sends no refused body; the next frame the host places ends the episode", async () => {
    const { delivery, handed, logs, replies, state, settled, timers } = setup();
    state.deliver = () => Promise.reject(new Error("the host is busy"));
    for (const [delivered, after] of [
      [1, 0],
      [2, 1_000],
      [3, 2_000],
    ] as const) {
      timers.advance(after);
      delivery.receive(relay({ seq: 1, delivered, reply: `_INBOX.try-${delivered}` }));
      await settled();
    }
    expect(repliesTo(replies, "_INBOX.try-1")).toEqual(["received", "refused:busy", "nak"]);
    expect(repliesTo(replies, "_INBOX.try-2")).toEqual(["received", "refused:busy", "nak"]);
    expect(repliesTo(replies, "_INBOX.try-3")).toEqual(["received", "done"]);
    expect(tookLines(logs)).toEqual([]);

    timers.advance(4_000);
    state.deliver = () => undefined;
    delivery.receive(relay({ seq: 2, reply: "_INBOX.next" }));
    handed.at(-1)?.done();

    expect(summaries(replies)).toEqual([["_INBOX.next", "refusal:taken:7000:3000:3:busy"]]);
    expect(repliesTo(replies, "_INBOX.next")).toEqual([
      "received",
      "refusal:taken:7000:3000:3:busy",
      "done",
    ]);
    expect(tookLines(logs)).toEqual([
      "consumer delivery: the host could not take frames for 7000 ms (refusals 3, classes busy, last refusal after 3000 ms, first frame 1, end taken)",
    ]);
  });

  test("a give-up that goes back to the stream, a lap after it and a frame after the close send no refused body", async () => {
    const { delivery, notice, replies, state, settled } = setup();
    notice.told = false;
    state.deliver = () => Promise.reject(new Error("the host is busy"));
    for (const delivered of [1, 2, 3, 4]) {
      delivery.receive(relay({ seq: 1, delivered, reply: `_INBOX.lap-${delivered}` }));
      await settled();
    }
    delivery.close();
    delivery.receive(relay({ seq: 2, reply: "_INBOX.after-close" }));

    expect(repliesTo(replies, "_INBOX.lap-2")).toEqual(["received", "refused:busy", "nak"]);
    expect(repliesTo(replies, "_INBOX.lap-3")).toEqual(["received", "nak"]);
    expect(repliesTo(replies, "_INBOX.lap-4")).toEqual(["received", "nak"]);
    expect(repliesTo(replies, "_INBOX.after-close")).toEqual(["nak"]);
  });

  test("a host's nak sends refused:<class> just before the nak, on each reply subject of its frame", () => {
    const { delivery, handed, replies, timers } = setup();
    delivery.receive(relay({ seq: 1, reply: "_INBOX.first" }));
    delivery.receive(relay({ seq: 1, delivered: 2, reply: "_INBOX.again" }));
    const before = replies.length;
    handed[0]?.nak("switch");

    expect(replies.slice(before)).toEqual([
      ["_INBOX.first", "refused:switch"],
      ["_INBOX.first", "nak"],
      ["_INBOX.again", "refused:switch"],
      ["_INBOX.again", "nak"],
    ]);
    timers.advance(2_000);
    delivery.receive(relay({ seq: 1, delivered: 3, reply: "_INBOX.back" }));
    expect(repliesTo(replies, "_INBOX.back")).toEqual([
      "received",
      "refusal:taken:2000:0:1:switch",
    ]);
  });

  test("an episode's classes are listed once each in the fixed order, and a nak naming none is other", async () => {
    const { delivery, replies, state, settled } = setup();
    const classes = [
      undefined,
      "startup_deferral",
      "claim_release",
      "shutdown",
      "switch",
      "other",
    ] as const;
    for (const [index, refusal] of classes.entries()) {
      state.deliver = (frame) => frame.nak(refusal);
      delivery.receive(relay({ seq: index + 1, reply: `_INBOX.refused-${index + 1}` }));
    }
    expect(repliesTo(replies, "_INBOX.refused-1")).toEqual(["received", "refused:other", "nak"]);
    state.deliver = () => Promise.reject(new Error("the host is busy"));
    delivery.receive(relay({ seq: 7 }));
    await settled();
    state.deliver = () => undefined;
    delivery.receive(relay({ seq: 8, reply: "_INBOX.taken" }));

    expect(summaries(replies)).toEqual([
      [
        "_INBOX.taken",
        "refusal:taken:0:0:7:busy+switch+shutdown+claim_release+startup_deferral+other",
      ],
    ]);
  });

  test("a frame answered done without reaching the host does not end the episode", async () => {
    const { delivery, replies, state, settled, timers } = setup({
      ledger: { delivered: (identity) => identity.event_id === "evt-3" },
    });
    state.deliver = () => Promise.reject(new Error("the host is busy"));
    delivery.receive(relay({ seq: 1 }));
    await settled();
    timers.advance(1_000);
    state.deliver = () => undefined;
    delivery.receive(relay({ seq: 2, subject: ISSUE, reply: "_INBOX.unfollowed" }));
    delivery.receive(relay({ seq: 3, reply: "_INBOX.written" }));
    expect(repliesTo(replies, "_INBOX.unfollowed")).toEqual(["received", "done"]);
    expect(repliesTo(replies, "_INBOX.written")).toEqual(["received", "done"]);

    timers.advance(1_000);
    delivery.receive(relay({ seq: 4, reply: "_INBOX.taken" }));

    expect(summaries(replies)).toEqual([["_INBOX.taken", "refusal:taken:2000:0:1:busy"]]);
  });

  test("each nak of close sends refused:<class> just before it, and the closed summary goes before the first frame's", async () => {
    const { delivery, logs, replies, state, settled, timers } = setup();
    state.deliver = () => Promise.reject(new Error("the host is busy"));
    delivery.receive(relay({ seq: 1, reply: "_INBOX.busy" }));
    await settled();
    timers.advance(1_000);
    const placing = deferred();
    state.deliver = () => placing.promise;
    delivery.receive(relay({ seq: 1, delivered: 2, reply: "_INBOX.held" }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.queued" }));
    timers.advance(3_000);
    const before = replies.length;

    delivery.close("shutdown");

    expect(replies.slice(before)).toEqual([
      ["_INBOX.held", "refusal:closed:4000:4000:3:busy+shutdown"],
      ["_INBOX.held", "refused:shutdown"],
      ["_INBOX.held", "nak"],
      ["_INBOX.queued", "refused:shutdown"],
      ["_INBOX.queued", "nak"],
    ]);
    expect(tookLines(logs)).toEqual([
      "consumer delivery: the host could not take frames for 4000 ms (refusals 3, classes busy+shutdown, last refusal after 4000 ms, first frame 1, end closed)",
    ]);
    placing.resolve();
    await settled();
    expect(replies).toHaveLength(before + 5);
  });

  test("closing with an episode open and no frame left to nak writes its line and sends no summary", async () => {
    const { delivery, logs, replies, state, settled, timers } = setup();
    state.deliver = () => Promise.reject(new Error("the host is busy"));
    delivery.receive(relay({ seq: 1 }));
    await settled();
    timers.advance(2_000);
    const before = replies.length;

    delivery.close();

    expect(replies).toHaveLength(before);
    expect(tookLines(logs)).toEqual([
      "consumer delivery: the host could not take frames for 2000 ms (refusals 1, classes busy, last refusal after 0 ms, first frame 1, end closed)",
    ]);
  });

  test("closing with no episode open and a frame still held is one refusal of 0 ms, as switch unless named", async () => {
    const { delivery, replies, state, settled } = setup();
    const placing = deferred();
    state.deliver = () => placing.promise;
    delivery.receive(relay({ seq: 1, reply: "_INBOX.held" }));

    delivery.close();
    placing.resolve();
    await settled();

    expect(repliesTo(replies, "_INBOX.held")).toEqual([
      "received",
      "refusal:closed:0:0:1:switch",
      "refused:switch",
      "nak",
    ]);
  });

  test("episode times are read on the monotonic clock, so a step of the wall clock changes none", async () => {
    const steady = { now: 50_000 };
    const { clock, delivery, replies, state, settled } = setup({
      monotonic: () => steady.now,
    });
    state.deliver = () => Promise.reject(new Error("the host is busy"));
    delivery.receive(relay({ seq: 1 }));
    await settled();
    clock.now += 3_600_000;
    steady.now += 1_500;
    state.deliver = () => undefined;
    delivery.receive(relay({ seq: 2, reply: "_INBOX.taken" }));

    expect(summaries(replies)).toEqual([["_INBOX.taken", "refusal:taken:1500:0:1:busy"]]);
  });

  test("an episode longer than ten digits of milliseconds reads 9999999999", async () => {
    const steady = { now: 0 };
    const { delivery, replies, state, settled } = setup({
      monotonic: () => steady.now,
    });
    state.deliver = () => Promise.reject(new Error("the host is busy"));
    delivery.receive(relay({ seq: 1 }));
    await settled();
    steady.now += 20_000_000_000;
    state.deliver = () => undefined;
    delivery.receive(relay({ seq: 2, reply: "_INBOX.taken" }));

    expect(summaries(replies)).toEqual([["_INBOX.taken", "refusal:taken:9999999999:0:1:busy"]]);
  });

  test("an episode clock that steps back reads 0 ms, never a negative time", async () => {
    const steady = { now: 50_000 };
    const { delivery, replies, state, settled } = setup({
      monotonic: () => steady.now,
    });
    state.deliver = () => Promise.reject(new Error("the host is busy"));
    delivery.receive(relay({ seq: 1 }));
    await settled();
    steady.now -= 5_000;
    state.deliver = () => undefined;
    delivery.receive(relay({ seq: 2, reply: "_INBOX.taken" }));

    expect(summaries(replies)).toEqual([["_INBOX.taken", "refusal:taken:0:0:1:busy"]]);
  });

  test("a publish that throws on a refused body or a summary keeps the answer after it and the frames after it", async () => {
    const { delivery, handed, logs, replies, state, settled } = setup({
      refusePublish: (body) => body.startsWith("refused:") || body.startsWith("refusal:"),
    });
    delivery.receive(relay({ seq: 1, reply: "_INBOX.refused" }));
    handed[0]?.nak("switch");
    delivery.receive(relay({ seq: 2, reply: "_INBOX.placed" }));
    handed[1]?.done();
    const placing = deferred();
    state.deliver = () => placing.promise;
    delivery.receive(relay({ seq: 3, reply: "_INBOX.held" }));
    delivery.close("shutdown");
    placing.resolve();
    await settled();

    expect(seqs(handed)).toEqual([1, 2, 3]);
    expect(repliesTo(replies, "_INBOX.refused")).toEqual(["received", "nak"]);
    expect(repliesTo(replies, "_INBOX.placed")).toEqual(["received", "done"]);
    expect(repliesTo(replies, "_INBOX.held")).toEqual(["received", "nak"]);
    expect(logs.filter((line) => line.endsWith(" failed"))).toEqual([
      "consumer delivery: reply refused:switch failed",
      "consumer delivery: reply refusal:taken:0:0:1:switch failed",
      "consumer delivery: reply refusal:closed:0:0:1:shutdown failed",
      "consumer delivery: reply refused:shutdown failed",
    ]);
  });

  test("a host log that throws on the episode line keeps the summary, the answer and the frames after it", () => {
    const { delivery, handed, replies } = setup({
      refuseLog: (message) => message.includes("could not take frames"),
    });
    delivery.receive(relay({ seq: 1 }));
    handed[0]?.nak("switch");
    delivery.receive(relay({ seq: 2, reply: "_INBOX.placed" }));
    handed[1]?.done();
    delivery.receive(relay({ seq: 3, reply: "_INBOX.next" }));

    expect(repliesTo(replies, "_INBOX.placed")).toEqual([
      "received",
      "refusal:taken:0:0:1:switch",
      "done",
    ]);
    expect(seqs(handed)).toEqual([1, 2, 3]);
    expect(repliesTo(replies, "_INBOX.next")).toEqual(["received"]);
  });

  test("control: a run the host never refused writes no line and sends no refused body or summary", () => {
    const { delivery, handed, logs, replies, timers } = setup();
    delivery.receive(relay({ seq: 1 }));
    handed[0]?.done();
    timers.advance(5_000);
    delivery.receive(relay({ seq: 2 }));
    handed[1]?.done();
    delivery.close();

    expect(tookLines(logs)).toEqual([]);
    expect(replies.map(([, body]) => body)).toEqual(["received", "done", "received", "done"]);
  });
});

describe("hand-off order", () => {
  test("frames go to the host in stream order, one at a time", async () => {
    const { delivery, handed, replies, state, settled } = setup();
    const first = deferred();
    state.deliver = (frame) => (frame.streamSeq === 1 ? first.promise : undefined);

    delivery.receive(relay({ seq: 1 }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.2" }));
    delivery.receive(relay({ seq: 3 }));

    expect(seqs(handed)).toEqual([1]);
    expect(repliesTo(replies, "_INBOX.2")).toEqual(["received"]);

    first.resolve();
    await settled();

    expect(seqs(handed)).toEqual([1, 2, 3]);
  });

  test("keeps the first monotonic receipt stamp while a frame waits behind another", async () => {
    const { delivery, handed, state, settled } = setup();
    const first = deferred();
    state.deliver = (frame) => (frame.streamSeq === 1 ? first.promise : undefined);
    let monotonicMs = 10;
    const now = spyOn(performance, "now").mockImplementation(() => monotonicMs);
    try {
      delivery.receive(relay({ seq: 1 }));
      monotonicMs = 20;
      delivery.receive(relay({ seq: 2 }));
      monotonicMs = 30;
      delivery.receive(relay({ seq: 2, delivered: 2 }));
      expect(seqs(handed)).toEqual([1]);

      first.resolve();
      now.mockRestore();
      await settled();

      expect(seqs(handed)).toEqual([1, 2]);
      expect(handed[1]?.receivedAtMonotonicMs).toBe(20);
    } finally {
      now.mockRestore();
    }
  });

  test("a released side question does not hold the next frame", async () => {
    const { delivery, handed, replies, state, settled } = setup();
    const modelCall = deferred();
    state.deliver = async (frame) => {
      if (frame.streamSeq !== 1) return;
      frame.release();
      await modelCall.promise;
      frame.done();
    };

    delivery.receive(relay({ seq: 1, reply: "_INBOX.1" }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.2" }));

    expect(seqs(handed)).toEqual([1, 2]);
    expect(repliesTo(replies, "_INBOX.2")).toEqual(["received"]);
    expect(repliesTo(replies, "_INBOX.1")).toEqual(["received"]);

    modelCall.resolve();
    await settled();

    expect(repliesTo(replies, "_INBOX.1")).toEqual(["received", "done"]);
  });

  test("a redelivery of a held frame joins it: handed once, answered on both inboxes", () => {
    const { delivery, handed, replies } = setup();
    delivery.receive(relay({ seq: 4, reply: "_INBOX.first" }));

    delivery.receive(relay({ seq: 4, delivered: 2, reply: "_INBOX.again" }));
    handed[0]?.done();

    expect(seqs(handed)).toEqual([4]);
    expect(repliesTo(replies, "_INBOX.first")).toEqual(["received", "done"]);
    expect(repliesTo(replies, "_INBOX.again")).toEqual(["received", "done"]);
  });
});

describe("frames already written", () => {
  test("a frame the restored ledger holds is answered done and not handed over", async () => {
    const clock = { now: T0 };
    const persisted: { snapshot?: LedgerSnapshot } = {};
    const before = deliveryLedger(clock, persisted);
    const first = setup({ clock, ledger: before });
    first.state.deliver = async (frame) => {
      await before.recordDelivered({ event_id: `evt-${frame.streamSeq}` });
      frame.done();
    };
    first.delivery.receive(relay({ seq: 7, reply: "_INBOX.7" }));
    await first.settled();
    expect(repliesTo(first.replies, "_INBOX.7")).toEqual(["received", "done"]);

    const after = deliveryLedger(clock);
    after.restore(persisted.snapshot ?? { ledger: [] });
    const second = setup({ clock, ledger: after });
    second.delivery.receive(relay({ seq: 7, delivered: 2, reply: "_INBOX.7b" }));
    second.delivery.receive(relay({ seq: 8, reply: "_INBOX.8" }));

    expect(repliesTo(second.replies, "_INBOX.7b")).toEqual(["received", "done"]);
    expect(seqs(second.handed)).toEqual([8]);
  });

  test("answers a frame the ledger holds as it arrives, not behind the frame the host still holds", async () => {
    const written = new Set(["evt-2"]);
    const { delivery, handed, replies, state, settled } = setup({
      ledger: {
        delivered: (frame) => frame.event_id !== undefined && written.has(frame.event_id),
      },
    });
    const working = deferred();
    state.deliver = (frame) => (frame.streamSeq === 1 ? working.promise : undefined);
    const quiet = async () => {
      for (let tick = 0; tick < 5; tick += 1) await Promise.resolve();
    };

    delivery.receive(relay({ seq: 1, reply: "_INBOX.slow" }));
    await quiet();
    expect(seqs(handed)).toEqual([1]);

    delivery.receive(relay({ seq: 2, eventID: "evt-2", reply: "_INBOX.held" }));
    await quiet();

    expect(repliesTo(replies, "_INBOX.held")).toEqual(["received", "done"]);
    expect(seqs(handed)).toEqual([1]);

    working.resolve();
    await settled();
    expect(seqs(handed)).toEqual([1]);
  });

  test("a restart that hands back frames above a stuck one shows the recipient none of them again", async () => {
    const clock = { now: T0 };
    const persisted: { snapshot?: LedgerSnapshot } = {};
    const before = deliveryLedger(clock, persisted);
    const first = setup({ clock, ledger: before });
    first.notice.told = false;
    first.state.deliver = async (frame) => {
      if (frame.streamSeq === 1) throw new Error("render failed");
      await before.recordDelivered({ event_id: `evt-${frame.streamSeq}` });
      frame.done();
    };
    for (const [delivered, reply] of [
      [1, "_INBOX.stuck-1"],
      [2, "_INBOX.stuck-2"],
      [3, "_INBOX.stuck-3"],
    ] as const) {
      first.delivery.receive(relay({ seq: 1, delivered, reply }));
      await first.settled();
    }
    first.delivery.receive(relay({ seq: 2, reply: "_INBOX.2" }));
    first.delivery.receive(relay({ seq: 3, reply: "_INBOX.3" }));
    await first.settled();

    expect(repliesTo(first.replies, "_INBOX.stuck-3")).toEqual(["received", "nak"]);
    expect(repliesTo(first.replies, "_INBOX.2")).toEqual([
      "received",
      "refusal:taken:0:0:3:busy",
      "done",
    ]);
    expect(repliesTo(first.replies, "_INBOX.3")).toEqual(["received", "done"]);

    const after = deliveryLedger(clock);
    after.restore(persisted.snapshot ?? { ledger: [] });
    const second = setup({ clock, ledger: after });
    second.notice.told = false;
    second.state.deliver = (frame) => {
      if (frame.streamSeq === 1) throw new Error("render failed");
      frame.done();
    };
    for (const [seq, delivered, reply] of [
      [1, 4, "_INBOX.again-1"],
      [2, 2, "_INBOX.again-2"],
      [3, 2, "_INBOX.again-3"],
    ] as const) {
      second.delivery.receive(relay({ seq, delivered, reply }));
      await second.settled();
    }

    expect(seqs(second.handed)).toEqual([1]);
    expect(repliesTo(second.replies, "_INBOX.again-2")).toEqual(["received", "done"]);
    expect(repliesTo(second.replies, "_INBOX.again-3")).toEqual(["received", "done"]);
  });

  test("a copy written while it waited in the queue is answered done when its turn comes", async () => {
    const written = new Set<string>();
    const { delivery, handed, replies, state, settled } = setup({
      ledger: {
        delivered: (frame) => frame.event_id !== undefined && written.has(frame.event_id),
      },
    });
    const first = deferred();
    state.deliver = (frame) => (frame.streamSeq === 1 ? first.promise : undefined);
    delivery.receive(relay({ seq: 1, eventID: "evt-same" }));
    delivery.receive(relay({ seq: 2, subject: AGENT, eventID: "evt-same", reply: "_INBOX.2" }));

    written.add("evt-same");
    handed[0]?.done();
    first.resolve();
    await settled();

    expect(seqs(handed)).toEqual([1]);
    expect(repliesTo(replies, "_INBOX.2")).toEqual(["received", "done"]);
  });

  test("a copy of a frame received but not yet written is written once and answered on every inbox", async () => {
    const clock = { now: T0 };
    const ledger = deliveryLedger(clock);
    const writes: number[] = [];
    const { delivery, handed, replies, state, settled } = setup({ clock, ledger });
    const write = Promise.withResolvers<void>();
    state.deliver = async (frame) => {
      frame.release();
      await write.promise;
      writes.push(frame.streamSeq);
      await ledger.recordDelivered({ event_id: `evt-${frame.streamSeq}` });
      frame.done();
    };

    delivery.receive(relay({ seq: 9, reply: "_INBOX.9" }));
    expect(seqs(handed)).toEqual([9]);
    expect(repliesTo(replies, "_INBOX.9")).toEqual(["received"]);

    delivery.receive(relay({ seq: 9, delivered: 2, reply: "_INBOX.9b" }));
    expect(seqs(handed)).toEqual([9]);
    expect(repliesTo(replies, "_INBOX.9b")).toEqual(["received"]);

    write.resolve();
    await settled();
    expect(repliesTo(replies, "_INBOX.9")).toEqual(["received", "done"]);
    expect(repliesTo(replies, "_INBOX.9b")).toEqual(["received", "done"]);

    delivery.receive(relay({ seq: 9, delivered: 3, reply: "_INBOX.9c" }));
    await settled();

    expect(seqs(handed)).toEqual([9]);
    expect(writes).toEqual([9]);
    expect(repliesTo(replies, "_INBOX.9c")).toEqual(["received", "done"]);
  });

  test("a default-branch copy and its workflow envelope reach the host once, as the copy", async () => {
    const clock = { now: T0 };
    const ledger = deliveryLedger(clock);
    const { delivery, handed, replies, state, settled } = setup({ clock, ledger });
    state.deliver = async (frame) => {
      await ledger.recordDelivered(JSON.parse(frame.data));
      frame.done();
    };
    delivery.setFollowed(["notifications.github.example-org.example-repo.>"]);
    const copy =
      "notifications.github.example-org.example-repo.default_branch.workflow.nightly_yaml.completed.schedule";
    const workflow =
      "notifications.github.example-org.example-repo.workflow.nightly_yaml.completed";
    const stored = (topic: string) =>
      JSON.stringify({
        event_id: "evt-run-500",
        source: "github",
        source_event_id: "delivery-run-500",
        topic,
        dedupe_key: "github.delivery-run-500",
        issued_at: T0,
        payload_summary: "workflow Nightly main run 500 completed/failure",
        payload: JSON.stringify({
          kind: "workflow",
          action: "completed",
          repo: "example-org/example-repo",
          workflow: "Nightly",
          path: ".github/workflows/nightly.yaml",
          event: "schedule",
          head_branch: "main",
          conclusion: "failure",
          run_id: "500",
        }),
        trace_id: "trace-run-500",
      });

    delivery.receive(
      relay({
        seq: 41,
        subject: copy,
        payload: stored(copy),
        reply: "_INBOX.copy",
      })
    );
    await settled();
    delivery.receive(
      relay({
        seq: 42,
        subject: workflow,
        payload: stored(workflow),
        reply: "_INBOX.workflow",
      })
    );
    await settled();

    expect(handed.map((frame) => [frame.streamSeq, frame.subject])).toEqual([[41, copy]]);
    expect(repliesTo(replies, "_INBOX.copy")).toEqual(["received", "done"]);
    expect(repliesTo(replies, "_INBOX.workflow")).toEqual(["received", "done"]);
  });
  test("a session following the repository and CI receives both representations once", async () => {
    const clock = { now: T0 };
    const ledger = deliveryLedger(clock);
    const { delivery, handed, state, settled } = setup({ clock, ledger });
    state.deliver = async (frame) => {
      await ledger.recordDelivered(JSON.parse(frame.data));
      frame.done();
    };
    delivery.setFollowed([
      "notifications.github.acme.widgets.>",
      "notifications.github.acme.widgets.ci.>",
    ]);
    const normal = "notifications.github.acme.widgets.workflow.test.completed";
    const ci = "notifications.github.acme.widgets.ci.workflow_run.completed";
    const frame = (eventID: string, topic: string, key: string) =>
      JSON.stringify({
        event_id: eventID,
        source: "github",
        source_event_id: "delivery-1",
        topic,
        dedupe_key: key,
        issued_at: T0,
        payload_summary: "workflow completed",
        payload: "{}",
        trace_id: "trace-1",
      });
    delivery.receive(
      relay({
        seq: 1,
        subject: normal,
        payload: frame("normal-1", normal, "github.delivery-1"),
      })
    );
    await settled();
    delivery.receive(
      relay({
        seq: 2,
        subject: ci,
        payload: frame("ci-1", ci, "github-ci.delivery-1"),
      })
    );
    await settled();
    delivery.receive(
      relay({
        seq: 3,
        subject: ci,
        payload: frame("ci-retry", ci, "github-ci.delivery-1"),
      })
    );
    await settled();
    expect(handed.map((item) => item.subject)).toEqual([normal, ci]);
  });

  test("recipient restart: restored ledger deduplicates, fresh ledger does not, all IDs delivered exactly once", async () => {
    const clock = { now: T0 };

    const persisted: { snapshot?: LedgerSnapshot } = {};
    const before = deliveryLedger(clock, persisted);
    const first = setup({ clock, ledger: before });
    const acked = new Set<number>();
    first.state.deliver = async (frame) => {
      if (frame.streamSeq % 2 === 1) {
        await before.recordDelivered(JSON.parse(frame.data));
        acked.add(frame.streamSeq);
        frame.done();
      }
    };
    for (let seq = 1; seq <= 5; seq += 1) {
      first.delivery.receive(relay({ seq, reply: `_INBOX.ep1.${seq}` }));
    }
    await first.settled();
    expect(seqs(first.handed)).toEqual([1, 2, 3, 4, 5]);
    expect([...acked].sort()).toEqual([1, 3, 5]);

    const after = deliveryLedger(clock);
    after.restore(persisted.snapshot ?? { ledger: [] });
    const second = setup({ clock, ledger: after });
    const secondDelivered: number[] = [];
    second.state.deliver = async (frame) => {
      secondDelivered.push(frame.streamSeq);
      await after.recordDelivered(JSON.parse(frame.data));
      frame.done();
    };
    for (let seq = 1; seq <= 6; seq += 1) {
      second.delivery.receive(
        relay({ seq, delivered: seq <= 5 ? 2 : 1, reply: `_INBOX.ep2.${seq}` })
      );
    }
    await second.settled();

    expect(secondDelivered).toEqual([2, 4, 6]);
    expect(repliesTo(second.replies, "_INBOX.ep2.1")).toEqual(["received", "done"]);
    expect(repliesTo(second.replies, "_INBOX.ep2.3")).toEqual(["received", "done"]);
    expect(repliesTo(second.replies, "_INBOX.ep2.5")).toEqual(["received", "done"]);
    expect(repliesTo(second.replies, "_INBOX.ep2.2")).toEqual(["received", "done"]);
    expect(repliesTo(second.replies, "_INBOX.ep2.4")).toEqual(["received", "done"]);
    expect(repliesTo(second.replies, "_INBOX.ep2.6")).toEqual(["received", "done"]);

    const bypass = deliveryLedger(clock);
    const control = setup({ clock, ledger: bypass });
    const controlDelivered: number[] = [];
    control.state.deliver = async (frame) => {
      controlDelivered.push(frame.streamSeq);
      frame.done();
    };
    for (let seq = 1; seq <= 5; seq += 1) {
      control.delivery.receive(relay({ seq, delivered: 2, reply: `_INBOX.ctrl.${seq}` }));
    }
    await control.settled();
    expect(controlDelivered).toEqual([1, 2, 3, 4, 5]);
  });
});

describe("follow filter", () => {
  test("a repository wildcard does not follow an Event Streams event", () => {
    const { delivery, handed, replies } = setup();
    delivery.setFollowed([
      "notifications.github.acme.widgets.>",
      "notifications.github.acme.*.stream.7.>",
    ]);
    delivery.receive(
      relay({
        seq: 1,
        subject: "notifications.github.acme.widgets.stream.8.merge_conflict",
        reply: "_INBOX.not-followed",
      })
    );
    delivery.receive(
      relay({
        seq: 2,
        subject: "notifications.github.acme.widgets.stream.7.merge_conflict",
        reply: "_INBOX.followed",
      })
    );
    delivery.receive(
      relay({
        seq: 3,
        subject: "notifications.github.acme.widgets.pr.8",
        reply: "_INBOX.pull-request",
      })
    );
    expect(repliesTo(replies, "_INBOX.not-followed")).toEqual(["received", "done"]);
    expect(seqs(handed)).toEqual([2, 3]);
  });
  test("a repository wildcard does not follow an unrelated CI copy", () => {
    const { delivery, handed, replies } = setup();
    delivery.setFollowed([
      "notifications.github.acme.widgets.>",
      "notifications.github.acme.widgets.ci.workflow_job.>",
      "notifications.github.acme.*.ci.workflow_job.completed",
    ]);
    delivery.receive(
      relay({
        seq: 1,
        subject: "notifications.github.acme.widgets.ci.check_run.completed",
        reply: "_INBOX.not-followed",
      })
    );
    delivery.receive(
      relay({
        seq: 2,
        subject: "notifications.github.acme.widgets.ci.workflow_job.completed",
        reply: "_INBOX.followed",
      })
    );
    expect(repliesTo(replies, "_INBOX.not-followed")).toEqual(["received", "done"]);
    expect(seqs(handed)).toEqual([2]);
  });
  test.each(namedOnlyFollow.cases)(
    "the shared named-only follow table: $topic on $subject follows: $follows",
    (row) => {
      const { delivery, handed } = setup();
      delivery.setFollowed([row.topic]);
      delivery.receive(relay({ seq: 1, subject: row.subject, reply: "_INBOX.row" }));
      expect(seqs(handed)).toEqual(row.follows ? [1] : []);
    }
  );
  test("a frame on a subject the session does not follow is answered done and dropped", () => {
    const { delivery, handed, replies } = setup();
    delivery.receive(relay({ seq: 1, subject: ISSUE, reply: "_INBOX.1" }));

    expect(repliesTo(replies, "_INBOX.1")).toEqual(["received", "done"]);
    expect(handed).toEqual([]);
  });

  test("a short follow receives the canonical GitHub checks subject", () => {
    const { delivery, handed, replies } = setup();
    delivery.setFollowed(["github.acme.widgets.pr.7.>"]);
    delivery.receive(
      relay({
        seq: 1,
        subject: "notifications.github.acme.widgets.pr.7.checks",
        reply: "_INBOX.1",
      })
    );

    expect(seqs(handed)).toEqual([1]);
    expect(repliesTo(replies, "_INBOX.1")).toEqual(["received"]);
  });

  test("a frame stored before its topic was followed is dropped; one stored after is shown", () => {
    const { delivery, handed, replies, clock } = setup();
    clock.now = T0 + 10 * MINUTE;
    delivery.setFollowed([ISSUE_TOPIC]);

    delivery.receive(relay({ seq: 1, subject: ISSUE, storedAt: T0, reply: "_INBOX.1" }));
    delivery.receive(
      relay({
        seq: 2,
        subject: ISSUE,
        storedAt: T0 + 10 * MINUTE - FOLLOW_CLOCK_ALLOWANCE_MS,
      })
    );
    delivery.receive(relay({ seq: 3, subject: ISSUE, storedAt: T0 + 11 * MINUTE }));
    delivery.receive(
      relay({
        seq: 4,
        subject: "notifications.dispatch.issue.INFRA-1",
        storedAt: T0 + 11 * MINUTE,
      })
    );

    expect(repliesTo(replies, "_INBOX.1")).toEqual(["received", "done"]);
    expect(seqs(handed)).toEqual([2, 3, 4]);
  });

  test("a frame reaches the session in either form of a topic it follows", () => {
    const stored = T0 + MINUTE;
    for (const [followed, subject] of [
      [ISSUE_TOPIC, ISSUE],
      [ISSUE_TOPIC, "notifications.dispatch.issue.INFRA.INFRA-1.comment"],
      ["notifications.dispatch.issue.INFRA.INFRA-1.>", ISSUE],
      [
        "notifications.dispatch.issue.INFRA.INFRA-1.>",
        "notifications.dispatch.issue.INFRA.INFRA-1.comment",
      ],
    ] as const) {
      const { delivery, handed, replies } = setup();
      delivery.setFollowed([followed]);
      delivery.receive(relay({ seq: 1, subject, storedAt: stored, reply: "_INBOX.1" }));

      expect(seqs(handed), `${subject} while following ${followed}`).toEqual([1]);
      expect(repliesTo(replies, "_INBOX.1"), `${subject} while following ${followed}`).toEqual([
        "received",
      ]);
    }
  });

  test("the session's own agent subject is taken in either form, and no other session's", () => {
    for (const subject of [
      AGENT,
      "notifications.agent._.ses_a",
      "notifications.agent.PRIV.ses_a",
    ]) {
      const { delivery, handed } = setup();
      delivery.receive(relay({ seq: 1, subject, storedAt: T0 - 60 * MINUTE }));

      expect(seqs(handed), subject).toEqual([1]);
    }
    for (const subject of [
      "notifications.agent.ses_other",
      "notifications.agent._.ses_other",
      "notifications.agent.PRIV.ses_other",
    ]) {
      const { delivery, handed } = setup();
      delivery.receive(relay({ seq: 1, subject, storedAt: T0 - 60 * MINUTE }));

      expect(seqs(handed), subject).toEqual([]);
    }
  });

  test("each per-session form naming the session is taken with no follow, and none naming another session", () => {
    for (const subject of [
      "notifications.dispatch.agent.PRIV.ses_a",
      "notifications.dispatch.agent._.ses_a",
      "notifications.github._._.merge_state.ses_a.acme.widgets.7",
      "notifications.envoy.brokerwake.ses_a",
      "notifications.envoy.notice.PRIV.ses_a",
      "notifications.envoy.notice._.ses_a",
    ]) {
      const { delivery, handed } = setup();
      delivery.receive(relay({ seq: 1, subject, storedAt: T0 - 60 * MINUTE }));

      expect(seqs(handed), subject).toEqual([1]);
    }
    const wideFollows = [
      "notifications.dispatch.>",
      "notifications.github.>",
      "notifications.envoy.>",
    ];
    for (const followed of [[], wideFollows]) {
      for (const subject of [
        "notifications.dispatch.agent.PRIV.ses_other",
        "notifications.dispatch.agent._.ses_other",
        "notifications.github._._.merge_state.ses_other.acme.widgets.7",
        "notifications.envoy.brokerwake.ses_other",
        "notifications.envoy.notice.PRIV.ses_other",
        "notifications.envoy.notice._.ses_other",
      ]) {
        const { delivery, handed } = setup();
        delivery.setFollowed(followed);
        delivery.receive(relay({ seq: 1, subject, storedAt: T0 + MINUTE }));
        delivery.receive(relay({ seq: 2, subject: ISSUE, storedAt: T0 + MINUTE }));

        expect(seqs(handed), `${subject} following [${followed.join(", ")}]`).toEqual(
          followed.length === 0 ? [] : [2]
        );
      }
    }
  });

  test("a malformed per-session form that names the session's own id is no session's, whatever the follows cover", () => {
    const wideFollows = [
      "notifications.dispatch.>",
      "notifications.github.>",
      "notifications.envoy.>",
    ];
    for (const followed of [[], wideFollows]) {
      for (const subject of [
        "notifications.dispatch.agent.priv.ses_a",
        "notifications.dispatch.agent.PRIV.ses_a.x",
        "notifications.github._._.merge_state.ses_a.acme.widgets.07",
        "notifications.envoy.brokerwake.ses_a.x",
        "notifications.envoy.notice.priv.ses_a",
      ]) {
        const { delivery, handed } = setup();
        delivery.setFollowed(followed);
        delivery.receive(relay({ seq: 1, subject, storedAt: T0 + MINUTE }));
        delivery.receive(relay({ seq: 2, subject: ISSUE, storedAt: T0 + MINUTE }));

        expect(seqs(handed), `${subject} following [${followed.join(", ")}]`).toEqual(
          followed.length === 0 ? [] : [2]
        );
      }
    }
  });

  test("a topic's follow time survives a restart, and an unfollow forgets it", () => {
    const { delivery, clock } = setup();
    delivery.setFollowed([ISSUE_TOPIC]);
    const snapshot = delivery.snapshot();

    clock.now = T0 + 30 * MINUTE;
    const restarted = setup({ clock });
    restarted.delivery.restore(snapshot);
    restarted.delivery.setFollowed([ISSUE_TOPIC]);
    restarted.delivery.receive(relay({ seq: 5, subject: ISSUE, storedAt: T0 + 5 * MINUTE }));
    expect(seqs(restarted.handed)).toEqual([5]);

    restarted.delivery.setFollowed([]);
    restarted.delivery.setFollowed([ISSUE_TOPIC]);
    restarted.delivery.receive(relay({ seq: 6, subject: ISSUE, storedAt: T0 + 6 * MINUTE }));
    expect(seqs(restarted.handed)).toEqual([5]);
  });
});

describe("late frames", () => {
  test("a redelivered frame, or one stored before the epoch began, is late", () => {
    const { delivery, handed, clock } = setup();
    delivery.receive(relay({ seq: 1, storedAt: T0 + MINUTE }));
    delivery.receive(relay({ seq: 2, storedAt: T0 + MINUTE, delivered: 2 }));
    delivery.receive(relay({ seq: 3, storedAt: T0 - MINUTE }));
    clock.now = T0 + 5 * MINUTE;
    delivery.beginEpoch();
    delivery.receive(relay({ seq: 4, storedAt: T0 + 2 * MINUTE }));
    delivery.receive(relay({ seq: 5, storedAt: T0 + 6 * MINUTE }));

    expect(handed.map((frame) => [frame.streamSeq, frame.late])).toEqual([
      [1, false],
      [2, true],
      [3, true],
      [4, true],
      [5, false],
    ]);
  });

  test("a refused frame that comes back counted 1 again, after an ack-floor restart, is late", () => {
    const { delivery, handed } = setup();
    delivery.receive(relay({ seq: 1, reply: "_INBOX.first" }));
    handed[0]?.nak("busy");
    delivery.receive(relay({ seq: 1, reply: "_INBOX.restarted" }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.next" }));

    expect(handed.map((frame) => [frame.streamSeq, frame.delivered, frame.late])).toEqual([
      [1, 1, false],
      [1, 1, true],
      [2, 1, false],
    ]);
  });

  test("a new message at a held sequence, after the stream's sequences went back, is not late", () => {
    const { delivery, handed } = setup();
    delivery.receive(relay({ seq: 5, eventID: "old-5", storedAt: T0 + MINUTE }));
    handed[0]?.nak("busy");
    delivery.receive(relay({ seq: 5, eventID: "new-5", storedAt: T0 + 30 * MINUTE }));

    expect(handed.map((frame) => [frame.streamSeq, frame.delivered, frame.late])).toEqual([
      [5, 1, false],
      [5, 1, false],
    ]);
  });
});

describe("resume point", () => {
  test("below the lowest held frame, else the highest written; none before any", () => {
    const { delivery, handed } = setup();
    expect(delivery.resumePoint()).toBeUndefined();

    delivery.receive(relay({ seq: 5 }));
    delivery.receive(relay({ seq: 6 }));
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 4 });

    handed[1]?.done();
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 4 });
    handed[0]?.done();
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 6 });

    delivery.receive(relay({ seq: 9 }));
    handed[2]?.nak();
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 8 });
  });

  test("a held frame answered done as already written no longer holds the point below it", () => {
    const written = new Set<string>();
    const { delivery, handed } = setup({
      ledger: { delivered: (identity) => written.has(identity.event_id ?? "") },
    });
    delivery.receive(relay({ seq: 1 }));
    handed[0]?.nak("busy");
    written.add("evt-1");
    delivery.receive(relay({ seq: 1, reply: "_INBOX.again" }));
    delivery.receive(relay({ seq: 2 }));
    handed[1]?.done();

    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 2 });
  });

  test("a snapshot restores the point, and the registration carries it with the epoch", () => {
    const { delivery, handed, clock } = setup();
    delivery.receive(relay({ seq: 11 }));
    handed[0]?.done();
    const restarted = setup({ clock });

    restarted.delivery.restore(delivery.snapshot());

    expect(restarted.delivery.resumePoint()).toEqual({
      stream_id: STREAM,
      seq: 11,
    });
    expect(restarted.delivery.registration()).toEqual({
      consumer: true,
      epoch: restarted.delivery.epoch().id,
      resume: { stream_id: STREAM, seq: 11 },
    });
    expect(setup().delivery.registration()).not.toHaveProperty("resume");
  });

  const answerStarting = (consumerStart?: number): DeliveryAnswer => ({
    mode: "consumer",
    subject: deliverSubject(SESSION),
    stream_id: STREAM,
    gap: false,
    ...(consumerStart === undefined ? {} : { consumer_start: consumerStart }),
  });

  test("the consumer's start the answer carries is the floor the next registration resumes at", () => {
    const { delivery, persisted } = setup();

    delivery.answered(answerStarting(42));

    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 41 });
    expect(delivery.registration()).toEqual({
      consumer: true,
      epoch: delivery.epoch().id,
      resume: { stream_id: STREAM, seq: 41 },
    });
    expect(persisted.at(-1)?.resume).toEqual({ stream_id: STREAM, seq: 41 });
  });

  test("a consumer start below the point the session already holds does not lower it", () => {
    const { delivery, handed } = setup();
    delivery.receive(relay({ seq: 11 }));
    handed[0]?.done();

    delivery.answered(answerStarting(5));

    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 11 });
  });

  test("an answer with no consumer start, from an earlier listener, changes nothing", () => {
    const { delivery } = setup();
    delivery.restore({ resume: { stream_id: STREAM, seq: 11 }, follows: {} });
    const fresh = setup();

    delivery.answered(answerStarting());
    fresh.delivery.answered(answerStarting());

    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 11 });
    expect(fresh.delivery.resumePoint()).toBeUndefined();
    expect(fresh.delivery.registration()).not.toHaveProperty("resume");
  });

  test("each epoch is a new random string", () => {
    const { delivery } = setup();
    const before = delivery.epoch().id;

    expect(delivery.beginEpoch().id).not.toBe(before);
    expect(delivery.registration().epoch).toBe(delivery.epoch().id);
  });
});

describe("gaps", () => {
  test("a gap the answer reports is told once, not again by the frame after it", () => {
    const { delivery, gaps } = setup();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
    });
    delivery.receive(relay({ seq: 1, gap: true }));

    expect(gaps.map((notice) => notice.kind)).toEqual(["retention_gap"]);
  });

  test("a frame's gap is told when no answer reported it", () => {
    const { delivery, gaps } = setup();
    delivery.receive(relay({ seq: 1 }));
    delivery.receive(relay({ seq: 9, gap: true }));

    expect(gaps.map((notice) => notice.kind)).toEqual(["retention_gap"]);
  });

  test("an answer naming another stream than the resume point's is told once", () => {
    const { delivery, gaps } = setup();
    delivery.restore({
      resume: { stream_id: "stream-old", seq: 90 },
      follows: {},
    });

    const consumer = {
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
    } as const;
    delivery.registration();
    delivery.answered({ ...consumer, gap: true });
    delivery.registration();
    delivery.answered(consumer);

    expect(gaps.map((notice) => notice.kind)).toEqual(["stream_recreated"]);
    expect(delivery.resumePoint()).toBeUndefined();
  });

  test("a frame of another stream than the answer's floor is told once", () => {
    const { delivery, gaps } = setup();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 42,
    });
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 41 });

    delivery.receive(relay({ seq: 1, streamID: "stream-new" }));

    expect(gaps.map((notice) => notice.kind)).toEqual(["stream_recreated"]);
  });

  test("a frame from another stream than the resume point's, before the answer, is told once", () => {
    const { delivery, gaps } = setup();
    delivery.restore({
      resume: { stream_id: "stream-old", seq: 9 },
      follows: {},
    });

    delivery.registration();
    delivery.receive(relay({ seq: 1, streamID: "stream-new" }));
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: "stream-new",
      gap: true,
    });
    delivery.receive(relay({ seq: 2, streamID: "stream-new" }));

    expect(gaps.map((notice) => notice.kind)).toEqual(["stream_recreated"]);
  });

  test("a frame from the resume point's own stream, before the answer, tells nothing", () => {
    const { delivery, gaps } = setup();
    delivery.restore({
      resume: { stream_id: "stream-old", seq: 9 },
      follows: {},
    });

    delivery.registration();
    delivery.receive(relay({ seq: 10, streamID: "stream-old" }));
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: "stream-old",
      gap: false,
    });

    expect(gaps).toEqual([]);
  });

  test("a resume point past the stream's end is told once; the next resumes at the floor", () => {
    const { delivery, gaps, persisted } = setup();
    delivery.restore({ resume: { stream_id: STREAM, seq: 90 }, follows: {} });
    const answer = {
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      consumer_start: 5,
    } as const;

    expect(delivery.registration().resume).toEqual({
      stream_id: STREAM,
      seq: 90,
    });
    delivery.answered({ ...answer, gap: true });
    expect(delivery.registration().resume).toEqual({
      stream_id: STREAM,
      seq: 4,
    });
    delivery.answered({ ...answer, gap: false });

    expect(gaps.map((notice) => notice.kind)).toEqual(["retention_gap"]);
    expect(persisted.at(-1)?.resume).toEqual({ stream_id: STREAM, seq: 4 });
  });

  test("a standing consumer past the stream's end tells the gap once over every heartbeat", () => {
    const { delivery, gaps } = setup();
    delivery.restore({ resume: { stream_id: STREAM, seq: 90 }, follows: {} });
    const standing = {
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 60,
    } as const;

    for (let heartbeat = 0; heartbeat < 3; heartbeat++) {
      delivery.registration();
      delivery.answered(standing);
    }

    expect(gaps.map((notice) => notice.kind)).toEqual(["retention_gap"]);
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 59 });
  });

  test("a gap answered again after an answer with no gap is told again", () => {
    const { delivery, gaps } = setup();
    delivery.restore({ resume: { stream_id: STREAM, seq: 90 }, follows: {} });
    const answer = {
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      consumer_start: 5,
    } as const;

    delivery.registration();
    delivery.answered({ ...answer, gap: true });
    delivery.registration();
    delivery.answered({ ...answer, gap: false });
    expect(delivery.registration().resume).toEqual({
      stream_id: STREAM,
      seq: 4,
    });
    delivery.answered({ ...answer, gap: true });

    expect(gaps.map((notice) => notice.kind)).toEqual(["retention_gap", "retention_gap"]);
  });

  test("a gap told before restore is not told again after restore (identical gap)", () => {
    const { delivery, gaps, persisted, state } = setup();
    state.gap = () => "stored";
    delivery.restore({ resume: { stream_id: STREAM, seq: 90 }, follows: {} });
    const standing = {
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 60,
    } as const;

    delivery.registration();
    delivery.answered(standing);
    expect(gaps.map((notice) => notice.kind)).toEqual(["retention_gap"]);

    const snap = persisted.at(-1)!;
    expect(snap.gap_floor).toBe(59);

    const fresh = setup();
    fresh.state.gap = () => "stored";
    fresh.delivery.restore(snap);
    fresh.delivery.registration();
    fresh.delivery.answered(standing);

    expect(fresh.gaps).toEqual([]);
  });

  test("gap_floor in the snapshot survives restore with an old snapshot that has no gap_floor", () => {
    const { delivery, gaps } = setup();
    delivery.restore({ resume: { stream_id: STREAM, seq: 90 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 60,
    });

    expect(gaps.map((notice) => notice.kind)).toEqual(["retention_gap"]);
  });

  test("a rising floor after restore IS told again (new loss)", () => {
    const { delivery, gaps, persisted } = setup();
    delivery.restore({ resume: { stream_id: STREAM, seq: 90 }, follows: {} });
    const answer = {
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
    } as const;

    delivery.registration();
    delivery.answered({ ...answer, consumer_start: 60 });
    expect(gaps.map((notice) => notice.kind)).toEqual(["retention_gap"]);
    expect(persisted.at(-1)?.gap_floor).toBe(59);

    const snap = persisted.at(-1)!;
    const fresh = setup();
    fresh.delivery.restore(snap);

    fresh.delivery.registration();
    fresh.delivery.answered({ ...answer, consumer_start: 70 });

    expect(fresh.gaps.map((n) => n.kind)).toEqual(["retention_gap"]);
    expect(fresh.persisted.at(-1)?.gap_floor).toBe(69);
  });

  test("same floor at a later resume point after restore is NOT told again", () => {
    const { delivery, gaps } = setup();
    delivery.restore({
      resume: { stream_id: STREAM, seq: 70 },
      gap_floor: 59,
      follows: {},
    });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      consumer_start: 60,
      gap: true,
    });

    expect(gaps).toEqual([]);
  });

  test("gap_floor is cleared when the answer reports no gap", () => {
    const { delivery, gaps, persisted } = setup();
    delivery.restore({
      resume: { stream_id: STREAM, seq: 90 },
      gap_floor: 59,
      follows: {},
    });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      consumer_start: 60,
      gap: false,
    });

    const snap = persisted.at(-1)!;
    expect(snap.gap_floor).toBeUndefined();
    expect(gaps).toEqual([]);
  });

  test("gap_floor resets on stream switch", () => {
    const { delivery, gaps, persisted } = setup();
    delivery.restore({ resume: { stream_id: STREAM, seq: 90 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 60,
    });
    expect(gaps.map((notice) => notice.kind)).toEqual(["retention_gap"]);
    expect(persisted.at(-1)?.gap_floor).toBe(59);

    delivery.receive(relay({ seq: 1, streamID: "stream-new" }));
    expect(delivery.snapshot().gap_floor).toBeUndefined();
  });

  test("stream_recreated is still told (not suppressed by retention_gap changes)", () => {
    const { delivery, gaps } = setup();
    delivery.restore({ resume: { stream_id: "stream-old", seq: 90 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: "stream-new",
      gap: true,
    });

    expect(gaps.map((notice) => notice.kind)).toEqual(["stream_recreated"]);
  });

  test("stream_recreated with consumer_start does not produce retention_gap", () => {
    const { delivery, gaps } = setup();
    delivery.restore({ resume: { stream_id: "stream-old", seq: 90 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: "stream-new",
      gap: true,
      consumer_start: 151,
    });

    expect(gaps.map((notice) => notice.kind)).toEqual(["stream_recreated"]);
    expect(delivery.snapshot().gap_pending).toBeUndefined();
  });
  test("gap_floor is not persisted when the host rejects the gap notice synchronously", () => {
    const failGaps: ConsumerGapNotice[] = [];
    const persisted: ConsumerDeliverySnapshot[] = [];

    const failing = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          failGaps.push(notice);
          throw new Error("display failed");
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    failing.restore({ resume: { stream_id: STREAM, seq: 90 }, follows: {} });
    failing.registration();
    failing.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 60,
    });

    expect(failGaps.map((n) => n.kind)).toEqual(["retention_gap"]);
    const snap = persisted.at(-1);
    expect(snap?.gap_floor).toBeUndefined();
  });

  test("written=floor advances even when the host rejects the gap notice", () => {
    const persisted: ConsumerDeliverySnapshot[] = [];

    const failing = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          throw new Error("display failed");
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    failing.restore({ resume: { stream_id: STREAM, seq: 90 }, follows: {} });
    failing.registration();
    failing.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 60,
    });

    expect(failing.resumePoint()).toEqual({ stream_id: STREAM, seq: 59 });
    expect(persisted.at(-1)?.gap_floor).toBeUndefined();
  });

  test("an async host that resolves sets gap_floor via onAccepted callback", async () => {
    let display = deferred();
    const asyncGaps: ConsumerGapNotice[] = [];
    const persisted: ConsumerDeliverySnapshot[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          asyncGaps.push(notice);
          display = deferred();
          return display.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 90 }, follows: {} });
    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 60,
    });

    expect(asyncGaps.map((n) => n.kind)).toEqual(["retention_gap"]);
    expect(delivery.snapshot().gap_floor).toBeUndefined();

    display.resolve();
    await Promise.resolve();

    expect(delivery.snapshot().gap_floor).toBe(59);
  });

  test("an async host that rejects does NOT set gap_floor, allowing retry", async () => {
    let display = deferred();
    const asyncGaps: ConsumerGapNotice[] = [];
    const persisted: ConsumerDeliverySnapshot[] = [];
    const logs: string[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          asyncGaps.push(notice);
          display = deferred();
          return display.promise;
        },
        log: (message) => {
          logs.push(message);
        },
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 90 }, follows: {} });
    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 60,
    });

    expect(asyncGaps.map((n) => n.kind)).toEqual(["retention_gap"]);
    expect(delivery.snapshot().gap_floor).toBeUndefined();

    display.reject(new Error("showStatus failed"));
    await Promise.resolve();
    await Promise.resolve();

    expect(delivery.snapshot().gap_floor).toBeUndefined();
    expect(logs).toContain("consumer delivery: async gap display failed");

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 60,
    });

    expect(asyncGaps.map((n) => n.kind)).toEqual(["retention_gap", "retention_gap"]);
  });

  test("async gap_floor not set in snapshot if process crashes before resolution", () => {
    const persisted: ConsumerDeliverySnapshot[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => deferred().promise,
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 90 }, follows: {} });
    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 60,
    });

    const snap = persisted.at(-1)!;
    expect(snap.gap_floor).toBeUndefined();
    const fresh = setup();
    fresh.delivery.restore(snap);
    fresh.delivery.registration();
    fresh.delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 60,
    });
    expect(fresh.gaps.map((n) => n.kind)).toEqual(["retention_gap"]);
  });

  test("real retention: resume below stream floor (seq=100, consumer_start=151)", () => {
    const { delivery, gaps, persisted, state } = setup();
    state.gap = () => "stored";
    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    expect(gaps).toHaveLength(1);
    expect(gaps[0]?.kind).toBe("retention_gap");
    expect(gaps[0]?.message).toContain("may be missing");

    const snap = persisted.at(-1)!;
    expect(snap.gap_floor).toBe(150);
    expect(snap.resume).toEqual({ stream_id: STREAM, seq: 150 });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(gaps).toHaveLength(1);

    const restarted = setup();
    restarted.state.gap = () => "stored";
    restarted.delivery.restore(snap);
    restarted.delivery.registration();
    restarted.delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(restarted.gaps).toHaveLength(0);
  });

  test("rising floor 100→151 then 151→201 produces two notices", () => {
    const { delivery, gaps, persisted } = setup();
    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(gaps).toHaveLength(1);
    expect(persisted.at(-1)?.gap_floor).toBe(150);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 201,
    });
    expect(gaps).toHaveLength(2);
    expect(gaps[1]?.kind).toBe("retention_gap");
    expect(persisted.at(-1)?.gap_floor).toBe(200);
  });

  test("overlapping pending async: second gap during first pending replaces callback", async () => {
    const resolvers: Array<Deferred<void>> = [];
    const asyncGaps: ConsumerGapNotice[] = [];
    const persisted: ConsumerDeliverySnapshot[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          asyncGaps.push(notice);
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(asyncGaps).toHaveLength(1);
    expect(delivery.snapshot().gap_floor).toBeUndefined();

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 201,
    });
    expect(asyncGaps).toHaveLength(2);

    resolvers[0]?.resolve();
    await Promise.resolve();
    expect(delivery.snapshot().gap_floor).toBeUndefined();

    resolvers[1]?.resolve();
    await Promise.resolve();
    expect(delivery.snapshot().gap_floor).toBe(200);
  });

  test("async rejection retry when prior resume advances", async () => {
    let display = deferred();
    const asyncGaps: ConsumerGapNotice[] = [];
    const persisted: ConsumerDeliverySnapshot[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          asyncGaps.push(notice);
          display = deferred();
          return display.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(asyncGaps).toHaveLength(1);

    display.reject(new Error("showStatus failed"));
    await Promise.resolve();
    await Promise.resolve();

    expect(delivery.snapshot().gap_floor).toBeUndefined();
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 150 });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(asyncGaps).toHaveLength(2);

    display.resolve();
    await Promise.resolve();
    expect(delivery.snapshot().gap_floor).toBe(150);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(asyncGaps).toHaveLength(2);
  });

  test("late resolution after gap clears does NOT set gapFloor", async () => {
    let display = deferred();
    const persisted: ConsumerDeliverySnapshot[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          display = deferred();
          return display.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(delivery.snapshot().gap_floor).toBeUndefined();

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });
    expect(delivery.snapshot().gap_floor).toBeUndefined();

    display.resolve();
    await Promise.resolve();
    expect(delivery.snapshot().gap_floor).toBeUndefined();
  });

  test("late resolution after stream switch does NOT set gapFloor", async () => {
    const calls: Array<{ kind: string; resolver: Deferred<void> }> = [];
    const persisted: ConsumerDeliverySnapshot[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          const r = deferred();
          calls.push({ kind: notice.kind, resolver: r });
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(calls).toHaveLength(1);
    expect(calls[0]!.kind).toBe("retention_gap");
    expect(delivery.snapshot().gap_floor).toBeUndefined();

    delivery.receive(relay({ seq: 1, streamID: "stream-new" }));
    expect(calls).toHaveLength(2);
    expect(calls[1]!.kind).toBe("stream_recreated");
    expect(delivery.snapshot().gap_floor).toBeUndefined();

    calls[0]!.resolver.resolve();
    await Promise.resolve();
    expect(delivery.snapshot().gap_floor).toBeUndefined();

    calls[1]!.resolver.resolve();
    await Promise.resolve();
    expect(delivery.snapshot().gap_floor).toBeUndefined();
  });

  test("same replay after restore with identical floor is not told", () => {
    const { delivery, gaps, persisted, state } = setup();
    state.gap = () => "stored";
    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(gaps).toHaveLength(1);
    const snap = persisted.at(-1)!;
    expect(snap.gap_floor).toBe(150);

    const fresh = setup();
    fresh.state.gap = () => "stored";
    fresh.delivery.restore(snap);
    fresh.delivery.registration();
    fresh.delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(fresh.gaps).toHaveLength(0);

    const snap2 = fresh.delivery.snapshot();
    const fresh2 = setup();
    fresh2.state.gap = () => "stored";
    fresh2.delivery.restore(snap2);
    fresh2.delivery.registration();
    fresh2.delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(fresh2.gaps).toHaveLength(0);
  });

  test("concurrent duplicate gap answers do not double-tell", () => {
    const { delivery, gaps } = setup();
    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    expect(gaps).toHaveLength(1);
  });

  test("roll-back case: asked.seq above floor (stream went back under resume)", () => {
    const { delivery, gaps, persisted } = setup();
    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 50,
    });

    expect(gaps).toHaveLength(1);
    expect(gaps[0]?.kind).toBe("retention_gap");

    const snap = persisted.at(-1)!;
    expect(snap.gap_floor).toBe(49);
    expect(snap.resume).toEqual({ stream_id: STREAM, seq: 49 });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 50,
    });
    expect(gaps).toHaveLength(1);
  });

  test("async concurrent identical pending floors: second answered does not double-tell", async () => {
    const resolvers: Array<Deferred<void>> = [];
    const asyncGaps: ConsumerGapNotice[] = [];
    const persisted: ConsumerDeliverySnapshot[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          asyncGaps.push(notice);
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(asyncGaps).toHaveLength(1);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(asyncGaps).toHaveLength(1);

    resolvers[0]!.resolve();
    await Promise.resolve();
    expect(delivery.snapshot().gap_floor).toBe(150);
  });

  test("async concurrent: rejected pending permits retry on next heartbeat", async () => {
    const resolvers: Array<Deferred<void>> = [];
    const asyncGaps: ConsumerGapNotice[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          asyncGaps.push(notice);
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(asyncGaps).toHaveLength(1);

    resolvers[0]!.reject(new Error("display failed"));
    await Promise.resolve();
    await Promise.resolve();

    expect(delivery.snapshot().gap_floor).toBeUndefined();

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(asyncGaps).toHaveLength(2);
  });

  test("async concurrent: older floor after pending rising floor is suppressed", async () => {
    const resolvers: Array<Deferred<void>> = [];
    const asyncGaps: ConsumerGapNotice[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          asyncGaps.push(notice);
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(asyncGaps).toHaveLength(1);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 201,
    });
    expect(asyncGaps).toHaveLength(2);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 161,
    });
    expect(asyncGaps).toHaveLength(2);
  });

  test("same-floor gap after consuming does not re-tell but roll-back lowers cursor", () => {
    const { delivery, gaps, handed } = setup();
    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(gaps).toHaveLength(1);
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 150 });

    for (let seq = 151; seq <= 160; seq++) delivery.receive(relay({ seq }));
    for (const frame of handed) frame.done();
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 160 });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    expect(gaps).toHaveLength(1);
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 150 });
    expect(delivery.snapshot().gap_floor).toBe(150);
  });

  test("close invalidates pending async gap callback", async () => {
    const calls: Array<{ kind: string; resolver: Deferred<void> }> = [];
    const persisted: ConsumerDeliverySnapshot[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          const r = deferred();
          calls.push({ kind: notice.kind, resolver: r });
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(calls).toHaveLength(1);
    expect(delivery.snapshot().gap_floor).toBeUndefined();

    delivery.close();

    calls[0]!.resolver.resolve();
    await Promise.resolve();
    expect(delivery.snapshot().gap_floor).toBeUndefined();
  });

  test("no lost or duplicate delivery after gap notice", () => {
    const { delivery, handed, gaps } = setup();
    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(gaps).toHaveLength(1);

    for (let seq = 151; seq <= 155; seq++) {
      delivery.receive(relay({ seq }));
    }

    for (const frame of handed) frame.done();

    expect(seqs(handed)).toEqual([151, 152, 153, 154, 155]);
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 155 });
  });

  test("replay after sync rejection: restart retries the gap notice", () => {
    const persisted: ConsumerDeliverySnapshot[] = [];
    let rejectGap = true;

    const failing = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          if (rejectGap) throw new Error("display failed");
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    failing.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });
    failing.registration();
    failing.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    const snap = persisted.at(-1)!;
    expect(snap.gap_floor).toBeUndefined();
    expect(snap.resume).toEqual({ stream_id: STREAM, seq: 150 });

    rejectGap = false;
    const fresh = setup();
    fresh.delivery.restore(snap);
    fresh.delivery.registration();
    fresh.delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    expect(fresh.gaps.map((n) => n.kind)).toEqual(["retention_gap"]);
    expect(fresh.delivery.snapshot().gap_floor).toBe(150);
  });

  test("crash before async acceptance on same stream: restart retells exactly once", async () => {
    const resolvers: Array<Deferred<void>> = [];
    const persisted: ConsumerDeliverySnapshot[] = [];

    const original = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    original.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    original.registration();
    original.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(resolvers).toHaveLength(1);

    const snap = persisted.at(-1)!;
    expect(snap.resume).toEqual({ stream_id: STREAM, seq: 150 });
    expect(snap.gap_floor).toBeUndefined();

    const fresh = setup();
    fresh.delivery.restore(snap);

    fresh.delivery.registration();
    fresh.delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    expect(fresh.gaps.map((n) => n.kind)).toEqual(["retention_gap"]);
    expect(fresh.delivery.snapshot().gap_floor).toBe(150);

    fresh.delivery.registration();
    fresh.delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(fresh.gaps).toHaveLength(1);
  });

  test("gap_pending set at tell time, host ack sets gap_floor but gap_pending survives", async () => {
    const resolvers: Array<Deferred<void>> = [];
    const persisted: ConsumerDeliverySnapshot[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    expect(delivery.snapshot().gap_pending).toBe(true);
    expect(delivery.snapshot().gap_floor).toBeUndefined();

    resolvers[0]!.resolve();
    await Promise.resolve();
    expect(delivery.snapshot().gap_pending).toBe(true);
    expect(delivery.snapshot().gap_floor).toBe(150);
    const snap = persisted.at(-1)!;
    expect(snap.gap_floor).toBe(150);
    expect(snap.gap_pending).toBe(true);
  });

  test("crash before host ack retells; crash after ack retells; crash after gapDisplayed does not", async () => {
    const resolvers: Array<Deferred<void>> = [];
    const persisted: ConsumerDeliverySnapshot[] = [];

    const original = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    original.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });
    original.registration();
    original.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    const preAckSnap = persisted.at(-1)!;
    expect(preAckSnap.gap_pending).toBe(true);
    expect(preAckSnap.gap_floor).toBeUndefined();

    const fresh = setup();
    fresh.delivery.restore(preAckSnap);
    fresh.delivery.registration();
    fresh.delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(fresh.gaps.map((n) => n.kind)).toEqual(["retention_gap"]);

    resolvers[0]!.resolve();
    await Promise.resolve();
    const postAckSnap = persisted.at(-1)!;
    expect(postAckSnap.gap_pending).toBe(true);
    expect(postAckSnap.gap_floor).toBe(150);

    const second = setup();
    second.delivery.restore(postAckSnap);
    second.delivery.registration();
    second.delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(second.gaps).toHaveLength(1);

    original.gapDisplayed();
    const displayedSnap = original.snapshot();
    expect(displayedSnap.gap_pending).toBeUndefined();
    expect(displayedSnap.gap_floor).toBe(150);

    const third = setup();
    third.delivery.restore(displayedSnap);
    third.delivery.registration();
    third.delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(third.gaps).toHaveLength(0);
    expect(third.delivery.snapshot().gap_floor).toBe(150);
  });

  test("a void gap callback persists gap_pending so the gap is retold after restart", () => {
    const persisted: ConsumerDeliverySnapshot[] = [];
    let gapCalls = 0;

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          gapCalls++;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });
    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    expect(gapCalls).toBe(1);
    const snap = persisted.at(-1)!;
    expect(snap.gap_floor).toBe(150);
    expect(snap.gap_pending).toBe(true);

    let freshGapCalls = 0;
    const fresh = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          freshGapCalls++;
          return "stored";
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    fresh.restore(snap);
    fresh.registration();
    fresh.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    expect(freshGapCalls).toBe(1);
    expect(fresh.snapshot().gap_pending).toBeUndefined();
  });

  test("a stored gap callback does not retell after restart", () => {
    const persisted: ConsumerDeliverySnapshot[] = [];
    let gapCalls = 0;

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          gapCalls++;
          return "stored";
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });
    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    expect(gapCalls).toBe(1);
    const snap = persisted.at(-1)!;
    expect(snap.gap_floor).toBe(150);
    expect(snap.gap_pending).toBeUndefined();

    let freshGapCalls = 0;
    const fresh = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          freshGapCalls++;
          return "stored";
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    fresh.restore(snap);
    fresh.registration();
    fresh.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    expect(freshGapCalls).toBe(0);
  });

  test("a void gap retells after restart when the restore had no resume stream", () => {
    const persisted: ConsumerDeliverySnapshot[] = [];
    let gapCalls = 0;

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          gapCalls++;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 0,
    });

    expect(gapCalls).toBe(1);
    const snap = persisted.at(-1)!;
    expect(snap.gap_pending).toBe(true);
    expect(snap.resume).toBeUndefined();

    let freshGapCalls = 0;
    const fresh = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          freshGapCalls++;
          return "stored";
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    fresh.restore(snap);
    fresh.registration();
    fresh.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(freshGapCalls).toBe(1);
    expect(fresh.snapshot().gap_pending).toBeUndefined();
  });

  test("a stored gap callback with no resume stream does not retell after restart", () => {
    let gapCalls = 0;

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          gapCalls++;
          return "stored";
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 0,
    });

    expect(gapCalls).toBe(1);
    const snap = delivery.snapshot();
    expect(snap.gap_pending).toBeUndefined();
    expect(snap.resume).toBeUndefined();

    let freshGapCalls = 0;
    const fresh = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          freshGapCalls++;
          return "stored";
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    fresh.restore(snap);
    fresh.registration();
    fresh.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(freshGapCalls).toBe(0);
  });

  test("tell-once listener: gap: false after restart retells from saved record", async () => {
    const persisted: ConsumerDeliverySnapshot[] = [];
    const gaps: ConsumerGapNotice[] = [];
    const resolvers: Array<Deferred<void>> = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          gaps.push(notice);
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });
    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    expect(gaps).toHaveLength(1);
    expect(gaps[0]!.kind).toBe("retention_gap");
    expect(persisted.at(-1)!.gap_pending).toBe(true);

    resolvers[0]!.resolve();
    await Promise.resolve();
    expect(persisted.at(-1)!.gap_floor).toBe(150);
    expect(persisted.at(-1)!.gap_pending).toBe(true);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(persisted.at(-1)!.gap_floor).toBe(150);
    expect(persisted.at(-1)!.gap_pending).toBe(true);

    const snap = persisted.at(-1)!;
    const freshGaps: ConsumerGapNotice[] = [];

    const fresh = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          freshGaps.push(notice);
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    fresh.restore(snap);
    fresh.registration();
    fresh.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(freshGaps).toHaveLength(1);
    expect(freshGaps[0]!.kind).toBe("retention_gap");
  });

  test("tell-once listener: gap: false after gapDisplayed does NOT retell", async () => {
    const persisted: ConsumerDeliverySnapshot[] = [];
    const gaps: ConsumerGapNotice[] = [];
    const resolvers: Array<Deferred<void>> = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          gaps.push(notice);
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });
    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    expect(gaps).toHaveLength(1);
    resolvers[0]!.resolve();
    await Promise.resolve();

    delivery.gapDisplayed();
    expect(persisted.at(-1)!.gap_pending).toBeUndefined();
    expect(persisted.at(-1)!.gap_floor).toBe(150);

    const snap = persisted.at(-1)!;
    const freshGaps: ConsumerGapNotice[] = [];

    const fresh = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          freshGaps.push(notice);
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    fresh.restore(snap);
    fresh.registration();
    fresh.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(freshGaps).toHaveLength(0);
  });

  test("retell after restore: sync rejection retries on next registration", () => {
    const persisted: ConsumerDeliverySnapshot[] = [];
    const gaps: ConsumerGapNotice[] = [];
    const logs: string[] = [];

    const restoreSnap: ConsumerDeliverySnapshot = {
      resume: { stream_id: STREAM, seq: 150 },
      gap_pending: true,
      follows: {},
    };
    persisted.push(restoreSnap);

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          gaps.push(notice);
          throw new Error("display failed");
        },
        log: (msg) => {
          logs.push(msg);
        },
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });
    delivery.restore(restoreSnap);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(gaps).toHaveLength(1);
    expect(logs).toHaveLength(1);

    const durable = persisted.at(-1)!;
    expect(durable.gap_pending).toBe(true);

    const freshGaps: ConsumerGapNotice[] = [];
    const fresh = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          freshGaps.push(notice);
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });
    fresh.restore(durable);

    fresh.registration();
    fresh.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(freshGaps).toHaveLength(1);
    expect(fresh.snapshot().gap_pending).toBe(true);
    fresh.gapDisplayed();
    expect(persisted.at(-1)!.gap_pending).toBeUndefined();
  });

  test("retell after restore: async rejection retries on next registration", async () => {
    const persisted: ConsumerDeliverySnapshot[] = [];
    const gaps: ConsumerGapNotice[] = [];
    const logs: string[] = [];
    const resolvers: Array<Deferred<void>> = [];

    const restoreSnap: ConsumerDeliverySnapshot = {
      resume: { stream_id: STREAM, seq: 150 },
      gap_pending: true,
      follows: {},
    };
    persisted.push(restoreSnap);

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          gaps.push(notice);
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: (msg) => {
          logs.push(msg);
        },
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });
    delivery.restore(restoreSnap);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(gaps).toHaveLength(1);
    resolvers[0]!.reject(new Error("display failed"));
    await Promise.resolve();
    await Promise.resolve();
    expect(logs.some((m) => m.includes("async gap display failed"))).toBe(true);

    const durable = persisted.at(-1)!;
    expect(durable.gap_pending).toBe(true);

    const freshGaps: ConsumerGapNotice[] = [];
    const fresh = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          freshGaps.push(notice);
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });
    fresh.restore(durable);

    fresh.registration();
    fresh.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(freshGaps).toHaveLength(1);
    expect(fresh.snapshot().gap_pending).toBe(true);
    fresh.gapDisplayed();
    expect(persisted.at(-1)!.gap_pending).toBeUndefined();
  });

  test("retell after restore: no concurrent display while async is pending", async () => {
    const gaps: ConsumerGapNotice[] = [];
    const resolvers: Array<Deferred<void>> = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          gaps.push(notice);
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    delivery.restore({
      resume: { stream_id: STREAM, seq: 150 },
      gap_pending: true,
      follows: {},
    });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(gaps).toHaveLength(1);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(gaps).toHaveLength(1);
  });

  test("keyed gap without durableGap uses floor tracking", () => {
    const gaps: ConsumerGapNotice[] = [];
    const persisted: ConsumerDeliverySnapshot[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          gaps.push(notice);
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });
    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
      gap_key: { stream_id: STREAM, sequence: 101 },
    });

    expect(gaps).toHaveLength(1);
    expect(gaps[0]!.kind).toBe("retention_gap");
    expect(persisted.at(-1)!.gap_floor).toBe(150);
    expect(persisted.at(-1)!.gap_pending).toBeUndefined();

    delivery.gapDisplayed();
    const snap = persisted.at(-1)!;
    expect(snap.gap_pending).toBeUndefined();

    const freshGaps: ConsumerGapNotice[] = [];
    const fresh = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          freshGaps.push(notice);
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    fresh.restore(snap);
    fresh.registration();
    fresh.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
      gap_key: { stream_id: STREAM, sequence: 101 },
    });

    expect(freshGaps).toHaveLength(0);
  });

  test("first gap: sync throw records pending, retries on gap:false", () => {
    const persisted: ConsumerDeliverySnapshot[] = [];
    const gaps: ConsumerGapNotice[] = [];
    const logs: string[] = [];
    let shouldThrow = true;

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          gaps.push(notice);
          if (shouldThrow) throw new Error("display failed");
        },
        log: (msg) => {
          logs.push(msg);
        },
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    expect(gaps).toHaveLength(1);
    expect(logs).toHaveLength(1);
    expect(persisted.at(-1)!.gap_pending).toBe(true);
    expect(persisted.at(-1)!.gap_floor).toBeUndefined();

    shouldThrow = false;
    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(gaps).toHaveLength(2);
    expect(gaps[1]!.kind).toBe("retention_gap");

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(gaps).toHaveLength(2);
  });

  test("first gap: async rejection records pending, retries on gap:false", async () => {
    const persisted: ConsumerDeliverySnapshot[] = [];
    const gaps: ConsumerGapNotice[] = [];
    const logs: string[] = [];
    const resolvers: Array<Deferred<void>> = [];
    let asyncGap = true;

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          gaps.push(notice);
          if (asyncGap) {
            const r = deferred();
            resolvers.push(r);
            return r.promise;
          }
        },
        log: (msg) => {
          logs.push(msg);
        },
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    expect(gaps).toHaveLength(1);
    expect(persisted.at(-1)!.gap_pending).toBe(true);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(gaps).toHaveLength(1);

    resolvers[0]!.reject(new Error("display failed"));
    await Promise.resolve();
    await Promise.resolve();
    expect(logs.some((m) => m.includes("async gap display failed"))).toBe(true);
    expect(persisted.at(-1)!.gap_floor).toBeUndefined();

    asyncGap = false;
    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(gaps).toHaveLength(2);
  });

  test("first gap: sync throw then crash — restart retells", () => {
    const persisted: ConsumerDeliverySnapshot[] = [];
    const gaps: ConsumerGapNotice[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          throw new Error("display failed");
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });
    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    const snap = persisted.at(-1)!;
    expect(snap.gap_pending).toBe(true);
    expect(snap.gap_floor).toBeUndefined();

    const freshGaps: ConsumerGapNotice[] = [];
    const fresh = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          freshGaps.push(notice);
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    fresh.restore(snap);
    fresh.registration();
    fresh.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(freshGaps).toHaveLength(1);
    expect(freshGaps[0]!.kind).toBe("retention_gap");
  });

  test("restored pending with floor: retell fires and gapDisplayed consumes", () => {
    const snap: ConsumerDeliverySnapshot = {
      resume: { stream_id: STREAM, seq: 150 },
      gap_floor: 150,
      gap_pending: true,
      follows: {},
    };

    const freshGaps: ConsumerGapNotice[] = [];
    const freshPersisted: ConsumerDeliverySnapshot[] = [];
    const fresh = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          freshGaps.push(notice);
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        freshPersisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    fresh.restore(snap);
    fresh.registration();
    fresh.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(freshGaps).toHaveLength(1);
    expect(freshGaps[0]!.kind).toBe("retention_gap");
    expect(fresh.snapshot().gap_pending).toBe(true);
    fresh.gapDisplayed();
    expect(freshPersisted.at(-1)!.gap_pending).toBeUndefined();
    expect(freshPersisted.at(-1)!.gap_floor).toBe(150);
  });

  test("first gap: success control — three registrations, one display", () => {
    const gaps: ConsumerGapNotice[] = [];
    const persisted: ConsumerDeliverySnapshot[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          gaps.push(notice);
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    expect(gaps).toHaveLength(1);
    expect(persisted.at(-1)!.gap_floor).toBe(150);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(gaps).toHaveLength(1);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(gaps).toHaveLength(1);
  });

  test("rising floor after host ack starts a new gap_pending cycle", async () => {
    const resolvers: Array<Deferred<void>> = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(delivery.snapshot().gap_pending).toBe(true);
    resolvers[0]!.resolve();
    await Promise.resolve();
    expect(delivery.snapshot().gap_pending).toBe(true);
    expect(delivery.snapshot().gap_floor).toBe(150);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 201,
    });
    expect(delivery.snapshot().gap_pending).toBe(true);
    resolvers[1]!.resolve();
    await Promise.resolve();
    expect(delivery.snapshot().gap_floor).toBe(200);
    expect(delivery.snapshot().gap_pending).toBe(true);
  });

  test("gap:false while async write is pending preserves gap_pending for restart", async () => {
    const resolvers: Array<Deferred<void>> = [];
    const persisted: ConsumerDeliverySnapshot[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(delivery.snapshot().gap_pending).toBe(true);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
    });
    expect(delivery.snapshot().gap_pending).toBe(true);
    expect(delivery.snapshot().gap_floor).toBeUndefined();

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
    });
    expect(delivery.snapshot().gap_pending).toBe(true);
    expect(delivery.snapshot().gap_floor).toBeUndefined();

    expect(persisted.at(-1)!.gap_pending).toBe(true);

    resolvers[0]!.resolve();
    await Promise.resolve();
    expect(delivery.snapshot().gap_pending).toBe(true);
    expect(delivery.snapshot().gap_floor).toBeUndefined();

    delivery.gapDisplayed();
    expect(delivery.snapshot().gap_pending).toBeUndefined();
  });

  test("void gap callback survives gap:false heartbeat and retells after restart", () => {
    const persisted: ConsumerDeliverySnapshot[] = [];
    let gapCalls = 0;

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          gapCalls++;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(gapCalls).toBe(1);
    expect(delivery.snapshot().gap_pending).toBe(true);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });
    expect(delivery.snapshot().gap_pending).toBe(true);
    expect(delivery.snapshot().gap_floor).toBeUndefined();

    const snap = persisted.at(-1)!;
    expect(snap.gap_pending).toBe(true);

    let freshGapCalls = 0;
    const fresh = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          freshGapCalls++;
          return "stored";
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    fresh.restore(snap);
    fresh.registration();
    fresh.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(freshGapCalls).toBe(1);
    expect(fresh.snapshot().gap_pending).toBeUndefined();
  });

  test("void gap callback on first boot without floor survives gap:false heartbeat", () => {
    const persisted: ConsumerDeliverySnapshot[] = [];
    let gapCalls = 0;

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          gapCalls++;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 0,
    });
    expect(gapCalls).toBe(1);
    expect(delivery.snapshot().gap_pending).toBe(true);
    expect(delivery.snapshot().gap_floor).toBeUndefined();

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 0,
    });
    expect(delivery.snapshot().gap_pending).toBe(true);
    expect(delivery.snapshot().gap_floor).toBeUndefined();

    const snap = persisted.at(-1)!;
    expect(snap.gap_pending).toBe(true);
    expect(snap.resume).toBeUndefined();

    let freshGapCalls = 0;
    const fresh = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          freshGapCalls++;
          return "stored";
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    fresh.restore(snap);
    fresh.registration();
    fresh.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });

    expect(freshGapCalls).toBe(1);
    expect(fresh.snapshot().gap_pending).toBeUndefined();
  });

  test("restored gap_pending with no floor: retell in flight survives gap:false", async () => {
    const resolvers: Array<Deferred<void>> = [];
    const persisted: ConsumerDeliverySnapshot[] = [];
    const gaps: ConsumerGapNotice[] = [];

    const restoreSnap: ConsumerDeliverySnapshot = {
      resume: { stream_id: STREAM, seq: 150 },
      gap_pending: true,
      follows: {},
    };
    persisted.push(restoreSnap);

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          gaps.push(notice);
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });
    delivery.restore(restoreSnap);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });
    expect(gaps).toHaveLength(1);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
      consumer_start: 151,
    });
    expect(gaps).toHaveLength(1);
    expect(delivery.snapshot().gap_pending).toBe(true);

    resolvers[0]!.resolve();
    await Promise.resolve();
    expect(delivery.snapshot().gap_pending).toBe(true);

    delivery.gapDisplayed();
    expect(delivery.snapshot().gap_pending).toBeUndefined();

    const durable = persisted.at(-1)!;
    expect(durable.gap_pending).toBeUndefined();
  });

  test("repeated crash before host ack retells every restart", async () => {
    const resolvers: Array<Deferred<void>> = [];
    const persisted: ConsumerDeliverySnapshot[] = [];

    const original = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    original.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });
    original.registration();
    original.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    const snap = persisted.at(-1)!;
    expect(snap.gap_pending).toBe(true);

    const gapAnswer = {
      mode: "consumer" as const,
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true as const,
      consumer_start: 151,
    };

    const first = setup();
    first.delivery.restore(snap);
    first.delivery.registration();
    first.delivery.answered(gapAnswer);
    expect(first.gaps).toHaveLength(1);

    const second = setup();
    second.delivery.restore(snap);
    second.delivery.registration();
    second.delivery.answered(gapAnswer);
    expect(second.gaps).toHaveLength(1);
  });

  test("gapDisplayed clears gap_pending; host ack alone does not", async () => {
    const resolvers: Array<Deferred<void>> = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(delivery.snapshot().gap_pending).toBe(true);

    resolvers[0]!.resolve();
    await Promise.resolve();
    expect(delivery.snapshot().gap_pending).toBe(true);
    expect(delivery.snapshot().gap_floor).toBe(150);

    delivery.gapDisplayed();
    expect(delivery.snapshot().gap_pending).toBeUndefined();
  });

  test("same-floor repeated after host ack is suppressed in the same process", async () => {
    const resolvers: Array<Deferred<void>> = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    resolvers[0]!.resolve();
    await Promise.resolve();
    expect(delivery.snapshot().gap_floor).toBe(150);
    expect(delivery.snapshot().gap_pending).toBe(true);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(resolvers).toHaveLength(1);
  });

  test("restart after host ack without gapDisplayed retells the gap", async () => {
    const resolvers: Array<Deferred<void>> = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    resolvers[0]!.resolve();
    await Promise.resolve();
    const snap = delivery.snapshot();
    expect(snap.gap_pending).toBe(true);
    expect(snap.gap_floor).toBe(150);

    const restarted = setup();
    restarted.delivery.restore(snap);
    restarted.delivery.registration();
    restarted.delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(restarted.gaps).toHaveLength(1);
    expect(restarted.gaps[0]!.kind).toBe("retention_gap");
  });

  test("restart after gapDisplayed does NOT retell for same floor", async () => {
    const resolvers: Array<Deferred<void>> = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    resolvers[0]!.resolve();
    await Promise.resolve();
    delivery.gapDisplayed();
    const snap = delivery.snapshot();
    expect(snap.gap_pending).toBeUndefined();
    expect(snap.gap_floor).toBe(150);

    const restarted = setup();
    restarted.delivery.restore(snap);
    restarted.delivery.registration();
    restarted.delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(restarted.gaps).toHaveLength(0);
  });

  test("synchronous stored gap handler (Pi path): gap_pending not set", () => {
    const gapCalls: ConsumerGapNotice[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          gapCalls.push(notice);
          return "stored";
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });

    expect(gapCalls).toHaveLength(1);
    expect(gapCalls[0]!.kind).toBe("retention_gap");
    expect(delivery.snapshot().gap_floor).toBe(150);
    expect(delivery.snapshot().gap_pending).toBeUndefined();

    const snap = delivery.snapshot();
    const restarted = setup();
    restarted.delivery.restore(snap);
    restarted.delivery.registration();
    restarted.delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(restarted.gaps).toHaveLength(0);
  });

  test("async path: host ack does not clear gap_pending; gapDisplayed does", async () => {
    const resolvers: Array<Deferred<void>> = [];
    const gaps: ConsumerGapNotice[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: (notice) => {
          gaps.push(notice);
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(gaps).toHaveLength(1);
    expect(delivery.snapshot().gap_pending).toBe(true);

    resolvers[0]!.resolve();
    await Promise.resolve();
    expect(delivery.snapshot().gap_pending).toBe(true);
    expect(delivery.snapshot().gap_floor).toBe(150);

    delivery.gapDisplayed();
    expect(delivery.snapshot().gap_pending).toBeUndefined();

    const snap = delivery.snapshot();
    const restarted = setup();
    restarted.delivery.restore(snap);
    restarted.delivery.registration();
    restarted.delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    expect(restarted.gaps).toHaveLength(0);
  });

  test("crash before host ack retells every restart until a synchronous handler confirms", async () => {
    const resolvers: Array<Deferred<void>> = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 100 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 151,
    });
    const snap = delivery.snapshot();
    expect(snap.gap_pending).toBe(true);

    const gapAnswer = {
      mode: "consumer" as const,
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true as const,
      consumer_start: 151,
    };

    const first = setup();
    first.delivery.restore(snap);
    first.delivery.registration();
    first.delivery.answered(gapAnswer);
    expect(first.gaps).toHaveLength(1);

    const second = setup();
    second.delivery.restore(snap);
    second.delivery.registration();
    second.delivery.answered(gapAnswer);
    expect(second.gaps).toHaveLength(1);
  });

  test("idle session: kill after queue acceptance before display retells on restart", async () => {
    const resolvers: Array<Deferred<void>> = [];
    const persisted: ConsumerDeliverySnapshot[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 50 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 101,
    });

    const snap = persisted.at(-1)!;
    expect(snap.gap_pending).toBe(true);
    expect(snap.gap_floor).toBeUndefined();

    const restarted = setup();
    restarted.delivery.restore(snap);
    restarted.delivery.registration();
    restarted.delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 101,
    });
    expect(restarted.gaps).toHaveLength(1);
    expect(restarted.gaps[0]!.kind).toBe("retention_gap");
  });

  test("idle session: kill after display before turn end retells on restart", async () => {
    const resolvers: Array<Deferred<void>> = [];
    const persisted: ConsumerDeliverySnapshot[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => {
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 50 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 101,
    });

    resolvers[0]!.resolve();
    await Promise.resolve();

    const snap = persisted.at(-1)!;
    expect(snap.gap_floor).toBe(100);
    expect(snap.gap_pending).toBe(true);

    const restarted = setup();
    restarted.delivery.restore(snap);
    restarted.delivery.registration();
    restarted.delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 101,
    });
    expect(restarted.gaps).toHaveLength(1);
    expect(restarted.gaps[0]!.kind).toBe("retention_gap");
  });

  test("active session: gap during delivery does not issue extra model requests", async () => {
    const resolvers: Array<Deferred<void>> = [];
    const gaps: ConsumerGapNotice[] = [];
    const handed: ConsumerFrame[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: (frame) => {
          handed.push(frame);
        },
        gap: (notice) => {
          gaps.push(notice);
          const r = deferred();
          resolvers.push(r);
          return r.promise;
        },
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: () => true,
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 50 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 101,
    });

    expect(gaps).toHaveLength(1);
    expect(gaps[0]!.kind).toBe("retention_gap");

    delivery.receive(relay({ seq: 101 }));
    expect(handed).toHaveLength(1);

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 101,
    });
    expect(gaps).toHaveLength(1);
  });

  test("stream_recreated is distinct from retention_gap — not suppressed by gap_floor", () => {
    const { delivery, gaps, persisted } = setup();
    delivery.restore({ resume: { stream_id: "stream-old", seq: 90 }, follows: {} });

    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: "stream-old",
      gap: true,
      consumer_start: 60,
    });
    expect(gaps.map((n) => n.kind)).toEqual(["retention_gap"]);

    delivery.receive(relay({ seq: 1, streamID: "stream-new" }));
    expect(gaps.map((n) => n.kind)).toEqual(["retention_gap", "stream_recreated"]);

    expect(delivery.snapshot().gap_floor).toBeUndefined();
  });

  test("gapDisplayed is idempotent and does not persist when already clear", () => {
    const persisted: ConsumerDeliverySnapshot[] = [];

    const delivery = createConsumerDelivery({
      sessionID: SESSION,
      host: {
        deliver: () => undefined,
        gap: () => "stored",
        log: () => undefined,
      },
      publish: () => undefined,
      ledger: { delivered: () => false, liveFailed: async () => true },
      persist: (snapshot) => {
        persisted.push(snapshot);
        return true;
      },
      now: () => T0,
    });

    delivery.restore({ resume: { stream_id: STREAM, seq: 50 }, follows: {} });
    delivery.registration();
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: true,
      consumer_start: 101,
    });

    expect(delivery.snapshot().gap_pending).toBeUndefined();
    const countBefore = persisted.length;

    delivery.gapDisplayed();
    expect(persisted.length).toBe(countBefore);
  });
  const answerOn = (stream: string): DeliveryAnswer => ({
    mode: "consumer",
    subject: deliverSubject(SESSION),
    stream_id: stream,
    gap: false,
  });
  const savedSnapshot = (persisted: readonly ConsumerDeliverySnapshot[]) => {
    const saved = persisted.at(-1);
    if (saved === undefined) throw new Error("the delivery persisted no snapshot");
    return saved;
  };

  test("a replacement whose notice the host stored is saved with a frame already written, and a restart from it tells nothing", () => {
    const { delivery, gaps, handed, replies, persisted, state, clock } = setup({
      ledger: { delivered: (identity) => identity.event_id === "evt-1" },
    });
    state.gap = () => "stored";
    delivery.restore({ resume: { stream_id: "stream-old", seq: 9 }, follows: {} });
    delivery.registration();

    delivery.receive(relay({ seq: 1, streamID: "stream-new", reply: "_INBOX.1" }));

    expect(gaps.map((notice) => notice.kind)).toEqual(["stream_recreated"]);
    expect(handed).toEqual([]);
    expect(repliesTo(replies, "_INBOX.1")).toEqual(["received", "done"]);
    expect(persisted).toEqual([{ resume: { stream_id: "stream-new", seq: 1 }, follows: {} }]);

    const restarted = setup({ clock });
    restarted.delivery.restore(savedSnapshot(persisted));
    expect(restarted.delivery.registration().resume).toEqual({ stream_id: "stream-new", seq: 1 });
    restarted.delivery.answered(answerOn("stream-new"));
    restarted.delivery.receive(relay({ seq: 2, streamID: "stream-new" }));

    expect(restarted.gaps).toEqual([]);
    expect(seqs(restarted.handed)).toEqual([2]);
  });

  test("a replacement whose notice the host stored is saved below a frame still held, and a restart from it tells nothing", () => {
    const { delivery, gaps, handed, persisted, state, clock } = setup();
    state.gap = () => "stored";
    state.deliver = () => new Promise<void>(() => undefined);
    delivery.restore({ resume: { stream_id: "stream-old", seq: 9 }, follows: {} });
    delivery.registration();

    delivery.receive(relay({ seq: 3, streamID: "stream-new", reply: "_INBOX.3" }));
    delivery.receive(relay({ seq: 3, streamID: "stream-new", delivered: 2, reply: "_INBOX.3b" }));
    delivery.receive(relay({ seq: 4, streamID: "stream-new", reply: "_INBOX.4" }));

    expect(gaps.map((notice) => notice.kind)).toEqual(["stream_recreated"]);
    expect(seqs(handed)).toEqual([3]);
    expect(persisted).toEqual([{ resume: { stream_id: "stream-new", seq: 2 }, follows: {} }]);

    const restarted = setup({ clock });
    restarted.delivery.restore(savedSnapshot(persisted));
    expect(restarted.delivery.registration().resume).toEqual({ stream_id: "stream-new", seq: 2 });
    restarted.delivery.answered(answerOn("stream-new"));
    restarted.delivery.receive(relay({ seq: 3, streamID: "stream-new", delivered: 2 }));

    expect(restarted.gaps).toEqual([]);
    expect(seqs(restarted.handed)).toEqual([3]);
  });

  test("a replacement whose notice the host holds in memory preserves the old stream after the notification resolves", async () => {
    const { delivery, gaps, handed, persisted, state, clock } = setup();
    const gapDisplay = deferred();
    state.gap = (notice) => (notice.kind === "stream_recreated" ? gapDisplay.promise : undefined);
    state.deliver = () => new Promise<void>(() => undefined);
    const checkpoint: ConsumerDeliverySnapshot = {
      resume: { stream_id: "stream-old", seq: 9 },
      follows: {},
    };
    delivery.restore(checkpoint);
    delivery.registration();

    delivery.receive(relay({ seq: 3, streamID: "stream-new", reply: "_INBOX.3" }));

    expect(gaps.map((notice) => notice.kind)).toEqual(["stream_recreated"]);
    expect(seqs(handed)).toEqual([3]);

    gapDisplay.resolve();
    await Promise.resolve();

    const saved = persisted.at(-1) ?? checkpoint;
    expect(saved.resume).toEqual({ stream_id: "stream-old", seq: 9 });

    const restarted = setup({ clock });
    restarted.delivery.restore(saved);
    expect(restarted.delivery.registration().resume).toEqual({
      stream_id: "stream-old",
      seq: 9,
    });
    restarted.delivery.answered(answerOn("stream-new"));
    restarted.delivery.receive(relay({ seq: 3, streamID: "stream-new", delivered: 2 }));

    expect(restarted.gaps.map((notice) => notice.kind)).toEqual(["stream_recreated"]);
    expect(seqs(restarted.handed)).toEqual([3]);
  });

  test("a gap on the same stream whose notice the host stored is saved with its frame", () => {
    const { delivery, gaps, persisted, state } = setup({ ledger: { delivered: () => true } });
    state.gap = () => "stored";
    delivery.receive(relay({ seq: 1 }));
    expect(persisted).toEqual([]);

    delivery.receive(relay({ seq: 9, gap: true }));

    expect(gaps.map((notice) => notice.kind)).toEqual(["retention_gap"]);
    expect(persisted).toEqual([{ resume: { stream_id: STREAM, seq: 9 }, follows: {} }]);
  });

  test.each([
    ["does not say that it stored the notice", () => undefined],
    [
      "stored only the first of the frame's two notices",
      (notice: ConsumerGapNotice) => (notice.kind === "retention_gap" ? "stored" : undefined),
    ],
    [
      "stored only the second of the frame's two notices",
      (notice: ConsumerGapNotice) => (notice.kind === "stream_recreated" ? "stored" : undefined),
    ],
    [
      "threw",
      () => {
        throw new Error("the host refused the notice");
      },
    ],
  ] as const)("a host that %s keeps the old place, so a restart tells the loss again", (_, gap) => {
    const { delivery, gaps, persisted, state } = setup({ ledger: { delivered: () => true } });
    state.gap = gap;
    delivery.restore({ resume: { stream_id: "stream-old", seq: 9 }, follows: {} });
    delivery.registration();

    delivery.receive(relay({ seq: 1, streamID: "stream-new", gap: true }));

    expect(gaps.map((notice) => notice.kind)).toEqual(["retention_gap", "stream_recreated"]);
    expect(persisted).toEqual([]);
  });
});

describe("what the registration resumes at", () => {
  test("the session's own resume point once it has taken a frame", () => {
    const { delivery, handed } = setup();
    delivery.receive(relay({ seq: 20 }));
    handed[0]?.done();

    expect(delivery.registration().resume).toEqual({
      stream_id: STREAM,
      seq: 20,
    });
  });

  test("a topic counts as followed before a frame only when the follow predates it", () => {
    const { delivery, clock } = setup();
    delivery.setFollowed([ISSUE_TOPIC]);
    clock.now = T0 + MINUTE;

    expect(delivery.followedBefore(ISSUE_TOPIC, T0 + MINUTE)).toBe(true);
    expect(delivery.followedBefore(ISSUE_TOPIC, T0 - FOLLOW_CLOCK_ALLOWANCE_MS)).toBe(true);
    expect(delivery.followedBefore(ISSUE_TOPIC, T0 - FOLLOW_CLOCK_ALLOWANCE_MS - 1)).toBe(false);
    expect(delivery.followedBefore("notifications.team.alpha", T0 + MINUTE)).toBe(false);
  });
});

describe("persisting the snapshot", () => {
  test("a change is written once; what a restore brought back is not written again", () => {
    const { delivery, handed, persisted, clock } = setup();
    delivery.setFollowed([ISSUE_TOPIC]);
    delivery.setFollowed([ISSUE_TOPIC]);
    delivery.receive(relay({ seq: 4 }));
    handed[0]?.done();
    delivery.persist();
    delivery.persist();

    expect(persisted).toEqual([
      { follows: { [ISSUE_TOPIC]: T0 } },
      { resume: { stream_id: STREAM, seq: 4 }, follows: { [ISSUE_TOPIC]: T0 } },
    ]);

    const restarted = setup({ clock });
    restarted.delivery.restore(delivery.snapshot());
    restarted.delivery.setFollowed([ISSUE_TOPIC]);
    restarted.delivery.persist();

    expect(restarted.persisted).toEqual([]);
  });

  test("the session's own agent subject is not one of the follow times", () => {
    const { delivery } = setup();
    delivery.setFollowed([AGENT, ISSUE_TOPIC]);

    expect(delivery.snapshot().follows).toEqual({ [ISSUE_TOPIC]: T0 });
  });
});
