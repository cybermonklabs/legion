import { describe, expect, spyOn, test } from "bun:test";
import { decode } from "@toon-format/toon";
import {
  type ConsumerDeliveryOptions,
  type ConsumerDeliverySnapshot,
  ConsumerDeliverySnapshotSchema,
  type ConsumerFrame,
  type ConsumerGapNotice,
  createConsumerDelivery,
  DELIVER_SUBJECT_PREFIX,
  type DeliveryEvent,
  deliverSubject,
  FOLLOW_CLOCK_ALLOWANCE_MS,
  OWED_ANSWERS_KEPT,
  PLACED_KEYS_KEPT,
  RELAY_PROGRESS_INTERVAL_MS,
  RELAY_REFUSAL_BOUND_MS,
  type RefusalClass,
  UNDELIVERABLE_KEYS_KEPT,
  UNDELIVERABLE_STEP_LIMIT_MS,
  type UndeliverableAnswer,
  type UndeliverableFrame,
} from "../consumer-delivery";
import { INBOUND_CARD_MAX_BYTES, renderInbound } from "../delivery";
import { createDeliveryLedger, type DeliveryLedger, type LedgerSnapshot } from "../delivery-ledger";
import { decodeRelayFrame, RelayHeader, type RelayMessage } from "../relay-frame";
import type { DeliveryAnswer } from "../transport";
import { AGENT, SESSION } from "./consumer-session";
import { objectChainPastTheEncoder } from "./deep-json";

const ISSUE_TOPIC = "notifications.dispatch.issue.INFRA-1.>";
const ISSUE = "notifications.dispatch.issue.INFRA-1.comment";
const STREAM = "stream-1";
const T0 = Date.parse("2026-10-27T05:00:00Z");
const MINUTE = 60_000;

/**
 * The bytes of a person's Dispatch message to this session, sent as a Steer: a frame the host can
 * answer on Dispatch when the session will never be given it. Its event id is `evt-<seq>`.
 */
function dispatchMessage(seq: number): string {
  const person = { id: "alice", kind: "user" };
  const id = `00000000-0000-4000-8000-${String(seq).padStart(12, "0")}`;
  return JSON.stringify({
    dedupe_key: `agent.${SESSION}.${id}:steer`,
    event_id: `evt-${seq}`,
    issued_at: 1,
    payload: JSON.stringify({
      event: {
        actor: person,
        issue_key: null,
        payload: {
          author: person,
          body: `message ${seq}`,
          created_at: "2026-10-27T05:00:00Z",
          deliveries: [],
          id,
          in_reply_to: null,
          issue_key: null,
          target: `session:${SESSION}`,
        },
        type: "message.created",
      },
      delivery: { attempt: 1, mode: "steer" },
    }),
    payload_summary: `message ${seq}`,
    source: "dispatch",
    source_event_id: String(seq),
    topic: AGENT,
    trace_id: `trace-${seq}`,
  });
}

interface RelayInput {
  readonly seq: number;
  readonly subject?: string;
  readonly delivered?: number;
  readonly storedAt?: number;
  readonly gap?: boolean;
  readonly streamID?: string;
  readonly eventID?: string;
  readonly reply?: string;
  /** The frame's bytes, for a row driving what the client does with a frame it cannot read. */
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
  };
  return {
    data: new TextEncoder().encode(
      input.payload ??
        JSON.stringify({ event_id: input.eventID ?? `evt-${input.seq}`, source: "agent" })
    ),
    headers: { get: (name) => headers[name] ?? "" },
    reply: input.reply ?? `_INBOX.${input.seq}.${input.delivered ?? 1}`,
  };
}

/** Intervals and one-shot timers that fire as the fake clock moves. */
function fakeTimers(clock: { now: number }) {
  const running = new Set<{
    readonly ms: number;
    next: number;
    readonly once: boolean;
    readonly run: () => void;
  }>();
  return {
    every(ms: number, run: () => void) {
      const timer = { ms, next: clock.now + ms, once: false, run };
      running.add(timer);
      return () => running.delete(timer);
    },
    after(ms: number, run: () => void) {
      const timer = { ms, next: clock.now + ms, once: true, run };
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
        if (due.once) running.delete(due);
        else due.next += due.ms;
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

/** What the relay publishes on a frame's reply subject: a reply word, a refusal's class, or a
 *  refusal episode's summary. */
type Published = Parameters<ConsumerDeliveryOptions["publish"]>[1];

function setup(
  options: {
    readonly clock?: { now: number };
    /** The episode clock, the wall clock (`clock`) unless a row gives one of its own. */
    readonly monotonic?: () => number;
    readonly ledger?: Pick<DeliveryLedger, "delivered">;
    /** The give-up's own render, for the row driving a defect inside the renderer. */
    readonly render?: ConsumerDeliveryOptions["render"];
    /** A publish of a body this answers true for throws, and publishes nothing. */
    readonly refusePublish?: (body: Published) => boolean;
    /** A log line this answers true for throws, and is not logged. */
    readonly refuseLog?: (message: string) => boolean;
    /** A host with no `undeliverable` answer of its own, as a host of an earlier build. */
    readonly withoutHostAnswer?: boolean;
  } = {}
) {
  const clock = options.clock ?? { now: T0 };
  const timers = fakeTimers(clock);
  const replies: Array<readonly [string, Published]> = [];
  const handed: ConsumerFrame[] = [];
  const running: Promise<void>[] = [];
  const gaps: ConsumerGapNotice[] = [];
  // The failure notices shown through the ledger (`liveFailed`), each with the session it names:
  // the notice belongs to the session the frame was addressed to, not to whatever the host has
  // open when the frame gives up.
  const failed: Array<{ readonly session: string; readonly eventID: string | undefined }> = [];
  /** Every notice the undeliverable path started and the host's answers to it, which `settled`
   *  waits on unless a row makes them hang. */
  const notices: Promise<unknown>[] = [];
  // What the ledger answers a notice with: whether anybody was told. `hang` makes it never
  // answer, and `throwWith` makes `liveFailed` itself throw.
  const notice = {
    told: true,
    rejectWith: undefined as Error | undefined,
    throwWith: undefined as Error | undefined,
    hang: false,
  };
  // The frames the host's own undeliverable answer was called for, by sequence, and how it
  // answers: `hang` never, `rejectWith` with a rejection, `throwWith` with a throw, and otherwise
  // the next of `results` (`done` once they run out), `again` saying it did not reach the sender.
  const hostAnswered: number[] = [];
  const hostAnswer = {
    hang: false,
    rejectWith: undefined as Error | undefined,
    throwWith: undefined as Error | undefined,
    results: [] as UndeliverableAnswer[],
  };
  const logs: string[] = [];
  // The snapshots the host was asked to write, and how many replies were out at each write.
  const persisted: ConsumerDeliverySnapshot[] = [];
  const persistedAfter: number[] = [];
  // The delivery events the client recorded, in order (`ConsumerDeliveryOptions.record`).
  const recorded: DeliveryEvent[] = [];
  // The frames `close` handed back unhanded (`ConsumerDeliveryHost.returned`), with the class and
  // how many replies were out when each came; `throwWith` makes the hook throw.
  const returned: { seq: number; refusal: string; late: boolean; repliesBefore: number }[] = [];
  const returning = { throwWith: undefined as Error | undefined };
  // Each hand-off, notice and host answer, in the order the client made them.
  const steps: string[] = [];
  const state = {
    deliver: (_frame: ConsumerFrame): void | Promise<void> => undefined,
  };
  const config: ConsumerDeliveryOptions = {
    sessionID: SESSION,
    host: {
      deliver(frame) {
        handed.push(frame);
        steps.push(`deliver ${frame.streamSeq}`);
        const result = state.deliver(frame);
        if (result instanceof Promise) running.push(result);
        return result;
      },
      gap: (notice) => gaps.push(notice),
      returned: (frame, refusal) => {
        returned.push({
          seq: frame.streamSeq,
          refusal,
          late: frame.late,
          repliesBefore: replies.length,
        });
        if (returning.throwWith !== undefined) throw returning.throwWith;
      },
      log: (message) => {
        if (options.refuseLog?.(message) === true) throw new Error("the host's log refused it");
        logs.push(message);
      },
      ...(options.withoutHostAnswer === true
        ? {}
        : {
            undeliverable: (frame: UndeliverableFrame) => {
              hostAnswered.push(Number(frame.key.slice(frame.key.lastIndexOf(":") + 1)));
              steps.push(`host answer ${frame.key}`);
              if (hostAnswer.throwWith !== undefined) throw hostAnswer.throwWith;
              if (hostAnswer.hang) return new Promise<UndeliverableAnswer>(() => undefined);
              const answer =
                hostAnswer.rejectWith === undefined
                  ? Promise.resolve(hostAnswer.results.shift() ?? "done")
                  : Promise.reject(hostAnswer.rejectWith);
              notices.push(answer.catch(() => undefined));
              return answer;
            },
          }),
    },
    publish: (reply, body) => {
      if (options.refusePublish?.(body) === true) throw new Error("NATS refused the publish");
      replies.push([reply, body]);
    },
    ledger: {
      delivered: (identity) => options.ledger?.delivered(identity) ?? false,
      liveFailed: (session, envelope) => {
        failed.push({ session, eventID: envelope.event_id });
        steps.push("notice");
        if (notice.throwWith !== undefined) throw notice.throwWith;
        if (notice.hang) return new Promise<boolean>(() => undefined);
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
      persistedAfter.push(replies.length);
      return true;
    },
    now: () => clock.now,
    monotonic: options.monotonic ?? (() => clock.now),
    every: timers.every,
    after: timers.after,
    ...(options.render === undefined ? {} : { render: options.render }),
    record: (event) => recorded.push(event),
  };
  const delivery = createConsumerDelivery(config);
  /** Waits until every hand-off the host started has finished, those they let go included, and
   *  then waits on the notices and host answers the undeliverable path started, which run off the
   *  queue, so a row reading what they logged waits on them rather than on a count of
   *  microtasks. */
  const settled = async () => {
    let seen: number;
    do {
      seen = running.length + notices.length;
      await Promise.allSettled([...running, ...notices]);
      // The settle runs in the notice's own `then`, one microtask after it resolves.
      await Promise.resolve();
    } while (running.length + notices.length !== seen);
  };
  return {
    clock,
    timers,
    replies,
    recorded,
    returned,
    returning,
    steps,
    handed,
    gaps,
    failed,
    notice,
    hostAnswered,
    hostAnswer,
    logs,
    state,
    delivery,
    settled,
    persisted,
    persistedAfter,
    /** Moves the fake clock `ms`, then waits for the work it started (`settled`). */
    step: async (ms: number) => {
      timers.advance(ms);
      await settled();
    },
  };
}

const seqs = (frames: readonly ConsumerFrame[]) => frames.map((frame) => frame.streamSeq);
const repliesTo = (replies: ReadonlyArray<readonly [string, Published]>, reply: string) =>
  replies.filter(([to]) => to === reply).map(([, body]) => body);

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

  test("a frame that cannot decode is answered done and never handed over", () => {
    const { delivery, replies, handed, logs } = setup();
    delivery.receive({ data: "{}", headers: { get: () => "" }, reply: "_INBOX.bad" });

    expect(replies).toEqual([["_INBOX.bad", "done"]]);
    expect(handed).toEqual([]);
    expect(logs.some((line) => line.includes("undecodable"))).toBe(true);
  });

  // The listener's connection probe rides the relay subject with one header and no body. Read as
  // a frame it would move the resume point past stored messages; logged, it would put a line in
  // the session's log for every send to it.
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
    // A probe with no inbox asks nothing, so nothing answers it.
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

  // A nak after the host placed the frame is no refusal: the frames after it have gone to the
  // host already, so the frame goes back to the stream, as a frame the host leaves does.
  test("a nak after the host placed the frame goes to the relay once, and no reply after it", () => {
    const { delivery, replies, handed, timers } = setup();
    delivery.receive(relay({ seq: 1, reply: "_INBOX.1" }));

    handed[0]?.nak();
    handed[0]?.done();
    timers.advance(3 * RELAY_PROGRESS_INTERVAL_MS);

    expect(repliesTo(replies, "_INBOX.1")).toEqual(["received", "refused:other", "nak"]);
  });

  // A frame whose JSON spells half a surrogate pair alone made the card's TOON encoder throw, in
  // the host's render and in the give-up's alike, so the frame went back to the stream on every
  // delivery and nobody was ever told of it. The renderer reads the half as U+FFFD
  // (`parseFrameJSON`), so a host that renders the frame as every host does takes it at once.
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

  // A host that renders each frame as every host does and takes it, handed one frame up to six
  // times until the frame is answered done: each delivery's last answer, what the consumer
  // logged, and each card the host rendered.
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

  // A peer's message whose JSON payload is an object chain 9,999 levels deep made the card's TOON
  // encoder overflow the stack, in the host's render and in the give-up's alike, so the frame went
  // back to the stream on every delivery and nobody was ever told of it. The card shows such a
  // payload as the text its sender sent, so a host that renders the frame as every host does
  // takes it at once.
  test("a frame whose payload is nested 9,999 deep is shown as its text and taken, not sent again for ever", async () => {
    const nested = `${'{"a":'.repeat(9_999)}1${"}".repeat(9_999)}`;
    const payload = JSON.stringify({ event_id: "evt-deep", source: "agent", payload: nested });
    const { answers, logs, shown } = await takeUntilDone(payload, "_INBOX.deep");

    expect({ answers, logs, shown: shown.length }).toEqual({
      answers: ["done"],
      logs: [],
      shown: 1,
    });
    const card = decode(shown[0] ?? "") as { envoy: { id: string; message: unknown } };
    expect(card.envoy).toMatchObject({ id: "evt-deep", message: nested });
  });

  // An array chain 9,999 levels deep, a 20 KB frame, the encoder reaches the bottom of: its
  // layout indents every line below each level, and made a card of 100,060,107 bytes in the
  // session of every recipient. The card shows it as its text, under the bound, and is taken.
  test("a frame whose payload is an array chain 9,999 deep is taken, its card under the bound", async () => {
    const { delivery, logs, replies, state, settled } = setup();
    const shown: string[] = [];
    state.deliver = (frame) => {
      shown.push(renderInbound(frame.data, SESSION, frame.subject).content);
      frame.done();
    };
    const arrays = `${"[".repeat(9_999)}${"]".repeat(9_999)}`;
    const payload = JSON.stringify({ event_id: "evt-wide", source: "agent", payload: arrays });

    delivery.receive(relay({ seq: 1, reply: "_INBOX.wide", payload }));
    await settled();

    expect({ answers: repliesTo(replies, "_INBOX.wide"), logs, shown: shown.length }).toEqual({
      answers: ["received", "done"],
      logs: [],
      shown: 1,
    });
    expect(Buffer.byteLength(shown[0] ?? "")).toBeLessThanOrEqual(INBOUND_CARD_MAX_BYTES);
    const card = decode(shown[0] ?? "") as { envoy: { id: string; message: unknown } };
    expect(card.envoy).toMatchObject({ id: "evt-wide", message: arrays });
  });

  // The two fixes meet here. The card cannot lay out a payload nested 9,999 deep, so it shows the
  // payload as the text its sender sent; that text held half a surrogate pair alone, on which the
  // encoder throws as well, so the text fallback itself threw and the frame went back to the
  // stream for ever. The renderer reads the frame's text with each lone half as U+FFFD
  // (`parseFrameJSON`), so the text the fallback shows encodes and the frame is taken.
  test("a frame whose payload is nested 9,999 deep and holds half a surrogate pair alone is taken, shown as its text", async () => {
    const nested = `${'{"a":'.repeat(9_999)}"\ud800"${"}".repeat(9_999)}`;
    const payload = JSON.stringify({ event_id: "evt-deep-half", source: "agent", payload: nested });
    const { answers, logs, shown } = await takeUntilDone(payload, "_INBOX.deep-half");

    expect({ answers, logs, shown: shown.length }).toEqual({
      answers: ["done"],
      logs: [],
      shown: 1,
    });
    const card = decode(shown[0] ?? "") as { envoy: { id: string; message: unknown } };
    expect(card.envoy).toMatchObject({
      id: "evt-deep-half",
      message: nested.replace("\ud800", "\ufffd"),
    });
  });

  // A Dispatch event's actor carries whatever keys its sender put beside `kind` and `id`
  // (DispatchEventSchema passes them through). A card that cannot lay the event out shows it by
  // its owner, its type and the actor's `kind` and `id` (and `act`, which this actor has none of),
  // so an actor holding an object chain 100,000 deep, past the encoder's recursion and
  // JSON.stringify's, neither throws out of the render nor sends the frame back to the stream.
  //
  // The 30 s limit is a hang guard, not a budget: with `objectChainPastTheEncoder` this row took
  // 3.5 s to 7.2 s in a 2-CPU pod, past bun's unwritten 5,000 ms per-test default.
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
    expect(card.envoy.dispatch.actor).not.toHaveProperty("x");
  }, 30_000);

  test("closing the session answers nak for every unsettled frame and any later one", () => {
    const { delivery, replies } = setup();
    delivery.receive(relay({ seq: 1, reply: "_INBOX.1" }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.2" }));

    delivery.close();
    delivery.receive(relay({ seq: 3, reply: "_INBOX.3" }));

    // The close's two naks are that session's refusal episode: its summary goes on the first, and
    // each nak's class just before it.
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

/** `count` copies of one published body. */
const repeated = (count: number, body: Published): Published[] =>
  Array.from({ length: count }, () => body);

/** A frame's whole reply list when the host refuses it at 0, 1, 3, 7, 15 and 30 s as `refusal`:
 *  the last wait is cut to the 15 s left to the 30 s bound, so the frame's last hand-off is at the
 *  bound, and its refusal there makes it undeliverable. Its heartbeat goes out at 20 s. */
const refusedPastBound = (refusal: RefusalClass): Published[] => [
  "received",
  ...repeated(5, `refused:${refusal}`),
  "progress",
  `refused:${refusal}`,
  `refusal:undeliverable:30000:30000:6:${refusal}`,
  "undeliverable",
  "done",
];

/** The replies of a frame that waited behind one refused past the bound, and is taken then. */
const heldPastBound: Published[] = ["received", "progress", "done"];

/** A host that throws on frame 1 every time, and takes every other frame it is handed. */
const refusingFirst = (frame: ConsumerFrame) => {
  if (frame.streamSeq === 1) throw new Error("the host is busy");
};

// While the host refuses frame N, the client gives it no later frame of the session. It gives N
// to the host again itself, after waits of 1, 2, 4, 8 and 16 s, and sends no `nak`, so the server
// does not send N again after the frames behind it.
describe("strict order", () => {
  test("a refused frame holds the frames after it: a host throw, until the host takes it", async () => {
    const { delivery, handed, logs, replies, state, settled, step } = setup();
    let refusing = true;
    state.deliver = (frame) =>
      frame.streamSeq === 1 && refusing ? Promise.reject(new Error("the host is busy")) : undefined;
    delivery.receive(relay({ seq: 1, reply: "_INBOX.n" }));
    await settled();
    delivery.receive(relay({ seq: 2, reply: "_INBOX.next" }));
    await settled();
    expect(seqs(handed)).toEqual([1]);

    await step(999);
    expect(seqs(handed)).toEqual([1]);
    await step(1);
    expect(seqs(handed)).toEqual([1, 1]);
    // The second wait is 2 s, and the host takes the frame then: only then the next one goes.
    refusing = false;
    await step(1_999);
    expect(seqs(handed)).toEqual([1, 1]);
    await step(1);
    expect(seqs(handed)).toEqual([1, 1, 1, 2]);
    handed[2]?.done();
    handed[3]?.done();

    expect(repliesTo(replies, "_INBOX.n")).toEqual([
      "received",
      "refused:busy",
      "refused:busy",
      "refusal:taken:3000:1000:2:busy",
      "done",
    ]);
    expect(repliesTo(replies, "_INBOX.next")).toEqual(["received", "done"]);
    expect(logs.filter((line) => line.includes(" was refused "))).toEqual([
      "consumer delivery: frame 1 was refused (busy); it goes to the host again in 1000 ms",
      "consumer delivery: frame 1 was refused (busy); it goes to the host again in 2000 ms",
    ]);
  });

  test("a refused frame holds the frames after it: a host nak before placement, and a release of the refused hand-off places nothing", async () => {
    const { delivery, handed, replies, state, step } = setup();
    let refusing = true;
    state.deliver = (frame) => {
      if (frame.streamSeq === 1 && refusing) frame.nak("claim_release");
    };
    delivery.receive(relay({ seq: 1, reply: "_INBOX.n" }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.next" }));
    // The host returned after its own nak, and releases the hand-off it refused: neither places.
    handed[0]?.release();
    expect(seqs(handed)).toEqual([1]);

    refusing = false;
    await step(1_000);
    expect(seqs(handed)).toEqual([1, 1, 2]);
    handed[1]?.done();
    handed[2]?.done();

    expect(repliesTo(replies, "_INBOX.n")).toEqual([
      "received",
      "refused:claim_release",
      "refusal:taken:1000:0:1:claim_release",
      "done",
    ]);
    expect(repliesTo(replies, "_INBOX.next")).toEqual(["received", "done"]);
  });

  // A relay that restarts at its ack floor sends the refused frame again, on a new reply
  // subject, after the frames behind it; and a frame can arrive below one that waits.
  test("a refused frame holds the frames after it: a copy of it after a later frame, and a lower frame after a higher one, keep stream order", async () => {
    const { delivery, handed, replies, state, step } = setup();
    let refusing = true;
    state.deliver = (frame) => {
      if (frame.streamSeq === 1 && refusing) throw new Error("the host is busy");
    };
    delivery.receive(relay({ seq: 1, reply: "_INBOX.n" }));
    delivery.receive(relay({ seq: 3, reply: "_INBOX.third" }));
    delivery.receive(relay({ seq: 1, delivered: 2, reply: "_INBOX.copy" }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.second" }));
    expect(seqs(handed)).toEqual([1]);

    refusing = false;
    await step(1_000);
    expect(seqs(handed)).toEqual([1, 1, 2, 3]);
    for (const frame of handed.slice(1)) frame.done();

    expect(repliesTo(replies, "_INBOX.n")).toEqual([
      "received",
      "refused:busy",
      "refusal:taken:1000:0:1:busy",
      "done",
    ]);
    expect(repliesTo(replies, "_INBOX.copy")).toEqual([
      "received",
      "refusal:taken:1000:0:1:busy",
      "done",
    ]);
    expect(repliesTo(replies, "_INBOX.second")).toEqual(["received", "done"]);
    expect(repliesTo(replies, "_INBOX.third")).toEqual(["received", "done"]);
  });

  test("a refused frame holds the frames after it: a host that leaves naks it and each frame held, and nothing goes to the host after", async () => {
    const { delivery, handed, replies, state, step } = setup();
    state.deliver = refusingFirst;
    delivery.receive(relay({ seq: 1, reply: "_INBOX.n" }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.next" }));
    await step(500);

    delivery.close("shutdown");
    await step(60_000);
    delivery.receive(relay({ seq: 3, reply: "_INBOX.after" }));

    expect(seqs(handed)).toEqual([1]);
    expect(repliesTo(replies, "_INBOX.n")).toEqual([
      "received",
      "refused:busy",
      "refusal:closed:500:500:3:busy+shutdown",
      "refused:shutdown",
      "nak",
    ]);
    expect(repliesTo(replies, "_INBOX.next")).toEqual(["received", "refused:shutdown", "nak"]);
    expect(repliesTo(replies, "_INBOX.after")).toEqual(["nak"]);
  });

  // A frame that waited behind another was never the host's, so a host that leaves cannot answer
  // its sender from what it saw: `close` hands it back first, then naks it.
  test("a refused frame holds the frames after it: a host that leaves is handed back each frame it never got, before that frame's nak, and a throw stops nothing", async () => {
    const { delivery, logs, replies, returned, returning, state, step } = setup();
    returning.throwWith = new Error("the host could not answer the sender");
    state.deliver = refusingFirst;
    delivery.receive(relay({ seq: 1, reply: "_INBOX.n" }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.next" }));
    delivery.receive(relay({ seq: 3, reply: "_INBOX.third" }));
    await step(500);
    const before = replies.length;

    delivery.close("switch");

    // Frame 1 went to the host, which refused it; only 2 and 3 never did.
    expect(returned).toEqual([
      { seq: 2, refusal: "switch", late: false, repliesBefore: before + 3 },
      { seq: 3, refusal: "switch", late: false, repliesBefore: before + 5 },
    ]);
    expect(repliesTo(replies, "_INBOX.next")).toEqual(["received", "refused:switch", "nak"]);
    expect(repliesTo(replies, "_INBOX.third")).toEqual(["received", "refused:switch", "nak"]);
    expect(logs.filter((line) => line.includes("handing back"))).toEqual([
      "consumer delivery: handing back frame 2, which the host never got, failed",
      "consumer delivery: handing back frame 3, which the host never got, failed",
    ]);
  });

  // The episode clock stands still here, so the bound is not reached before the 20 s heartbeat.
  test("a refused frame holds the frames after it: progress goes on for it and for each frame behind it", async () => {
    const { delivery, replies, state, step } = setup({ monotonic: () => T0 });
    state.deliver = refusingFirst;
    delivery.receive(relay({ seq: 1, reply: "_INBOX.n" }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.next" }));

    await step(RELAY_PROGRESS_INTERVAL_MS);

    expect(repliesTo(replies, "_INBOX.n")).toEqual([
      "received",
      ...repeated(5, "refused:busy"),
      "progress",
    ]);
    expect(repliesTo(replies, "_INBOX.next")).toEqual(["received", "progress"]);
  });
});

// The bound counts from the first refusal of a frame. Each wait is cut to the time left to the
// bound, so the frame's last hand-off is at the bound, and only a refusal at or past it makes the
// frame undeliverable. The client records it, answers it, gives the host the next frame, and only
// then, off the queue, tells the session, and asks the host to answer the sender until the host
// says it did.
describe("the bound", () => {
  // Frame 1 is a person's Dispatch message, whose sender the host answers on Dispatch.
  const frameOne = dispatchMessage(1);

  test("a frame refused past the bound is recorded, answered undeliverable then done, and the host gets the next frame", async () => {
    const {
      delivery,
      failed,
      handed,
      hostAnswered,
      logs,
      persisted,
      persistedAfter,
      replies,
      state,
      settled,
      step,
    } = setup();
    expect(RELAY_REFUSAL_BOUND_MS).toBe(30_000);
    state.deliver = refusingFirst;
    delivery.receive(relay({ seq: 1, reply: "_INBOX.n", payload: frameOne }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.next" }));

    // No give-up before the bound: the fifth refusal, at 15 s, waits the 15 s left to it.
    await step(29_999);
    expect(seqs(handed)).toEqual([1, 1, 1, 1, 1]);
    expect(repliesTo(replies, "_INBOX.n")).toEqual([
      "received",
      ...repeated(5, "refused:busy"),
      "progress",
    ]);
    expect(persisted).toEqual([]);
    await step(1);

    expect(seqs(handed)).toEqual([1, 1, 1, 1, 1, 1, 2]);
    expect(repliesTo(replies, "_INBOX.n")).toEqual(refusedPastBound("busy"));
    // The record, with the host's answer owed, went to the host's store before any answer of the
    // frame's undeliverable end; the answer done, it is stored again without it.
    await settled();
    expect(persisted).toEqual([
      {
        resume: { stream_id: STREAM, seq: 0 },
        follows: {},
        undeliverable: [`${STREAM}:1`],
        owed: [{ key: `${STREAM}:1`, subject: AGENT, data: frameOne }],
      },
      { resume: { stream_id: STREAM, seq: 1 }, follows: {}, undeliverable: [`${STREAM}:1`] },
    ]);
    expect(repliesTo(replies.slice(0, persistedAfter[0]), "_INBOX.n")).toEqual([
      "received",
      ...repeated(5, "refused:busy"),
      "progress",
      "refused:busy",
    ]);
    expect(failed).toEqual([{ session: SESSION, eventID: "evt-1" }]);
    expect(hostAnswered).toEqual([1]);
    handed[6]?.done();
    expect(repliesTo(replies, "_INBOX.next")).toEqual(heldPastBound);
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 2 });
    expect(logs).toEqual([
      "consumer delivery: frame 1 was refused (busy); it goes to the host again in 1000 ms",
      "consumer delivery: frame 1 was refused (busy); it goes to the host again in 2000 ms",
      "consumer delivery: frame 1 was refused (busy); it goes to the host again in 4000 ms",
      "consumer delivery: frame 1 was refused (busy); it goes to the host again in 8000 ms",
      "consumer delivery: frame 1 was refused (busy); it goes to the host again in 15000 ms",
      "consumer delivery: frame 1 was refused for 30000 ms (6 refusals); it is undeliverable, and the frames after it go on",
      "consumer delivery: the host could not take frames for 30000 ms (refusals 6, classes busy, last refusal after 30000 ms, first frame 1, end undeliverable)",
    ]);
  });

  // The next frame goes to the host before the session is told and the host is asked to answer
  // the sender, also when the refusal at the bound comes from inside the client's own hand-off
  // (a `deliver` that throws at once, or one that answers `nak` before its first await, as a host
  // does for a relay that is no longer open). The host that refuses after an await is the
  // control: its refusal comes after the hand-off returned.
  const refusalTimings: readonly (readonly [
    string,
    (frame: ConsumerFrame) => void | Promise<void>,
  ])[] = [
    ["throws at once", refusingFirst],
    [
      "answers nak before its first await",
      async (frame) => {
        if (frame.streamSeq === 1) {
          frame.nak("switch");
          return;
        }
        await Promise.resolve();
      },
    ],
    [
      "rejects after an await",
      async (frame) => {
        await Promise.resolve();
        if (frame.streamSeq === 1) throw new Error("the host is busy");
      },
    ],
  ];
  test.each(refusalTimings)(
    "a frame refused past the bound: the next frame is handed before the notice and the host's answer start, for a host that %s",
    async (_timing, deliver) => {
      const { delivery, settled, state, step, steps } = setup();
      state.deliver = deliver;
      delivery.receive(relay({ seq: 1, payload: frameOne }));
      delivery.receive(relay({ seq: 2 }));
      await settled();
      await step(30_000);
      await settled();

      expect(steps.filter((name) => name !== "deliver 1")).toEqual([
        "deliver 2",
        "notice",
        `host answer ${STREAM}:1`,
      ]);
    }
  );

  test("a frame refused past the bound: a host that takes the frame at its last hand-off, at the bound, gets it and then the next frame", async () => {
    const { clock, delivery, handed, hostAnswered, persisted, replies, state, step } = setup();
    state.deliver = (frame) => {
      if (frame.streamSeq === 1 && clock.now < T0 + RELAY_REFUSAL_BOUND_MS) {
        throw new Error("the host is busy");
      }
    };
    delivery.receive(relay({ seq: 1, reply: "_INBOX.n" }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.next" }));

    await step(30_000);
    handed[5]?.done();
    handed[6]?.done();

    expect(seqs(handed)).toEqual([1, 1, 1, 1, 1, 1, 2]);
    expect(repliesTo(replies, "_INBOX.n")).toEqual([
      "received",
      ...repeated(5, "refused:busy"),
      "progress",
      "refusal:taken:30000:15000:5:busy",
      "done",
    ]);
    expect(repliesTo(replies, "_INBOX.next")).toEqual(heldPastBound);
    expect(hostAnswered).toEqual([]);
    expect(persisted).toEqual([]);
  });

  test("a frame refused past the bound: a notice and a host answer that never end hold no frame after it", async () => {
    const { delivery, handed, hostAnswer, logs, notice, replies, state, step } = setup();
    notice.hang = true;
    hostAnswer.hang = true;
    state.deliver = refusingFirst;
    delivery.receive(relay({ seq: 1, reply: "_INBOX.n", payload: frameOne }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.next" }));

    await step(30_000);
    expect(seqs(handed)).toEqual([1, 1, 1, 1, 1, 1, 2]);
    handed[6]?.done();
    expect(repliesTo(replies, "_INBOX.n")).toEqual(refusedPastBound("busy"));
    expect(repliesTo(replies, "_INBOX.next")).toEqual(heldPastBound);

    await step(UNDELIVERABLE_STEP_LIMIT_MS);
    expect(logs.slice(-2)).toEqual([
      "consumer delivery: the notice of undeliverable frame 1 did not end within 30000 ms",
      "consumer delivery: the host's answer to undeliverable frame 1 did not end within 30000 ms",
    ]);
  });

  test("a frame refused past the bound: a notice or a host answer that fails is logged and stops nothing", async () => {
    const rows = [
      {
        notice: { throwWith: new Error("the ledger threw") },
        hostAnswer: { rejectWith: new Error("Dispatch refused the reply") },
        logged: [
          "consumer delivery: the notice of undeliverable frame 1 failed",
          "consumer delivery: the host's answer to undeliverable frame 1 failed; it is asked again in 1000 ms",
        ],
      },
      {
        notice: { rejectWith: new Error("this host's own ledger rejected") },
        hostAnswer: { throwWith: new Error("the host's answer threw") },
        logged: [
          "consumer delivery: the host's answer to undeliverable frame 1 failed; it is asked again in 1000 ms",
          "consumer delivery: the notice of undeliverable frame 1 failed",
        ],
      },
      {
        notice: { told: false },
        hostAnswer: {},
        logged: ["consumer delivery: the notice of undeliverable frame 1 reached nobody"],
      },
    ];
    for (const { notice, hostAnswer, logged } of rows) {
      const row = setup();
      Object.assign(row.notice, notice);
      Object.assign(row.hostAnswer, hostAnswer);
      row.state.deliver = refusingFirst;
      row.delivery.receive(relay({ seq: 1, reply: "_INBOX.n", payload: frameOne }));
      row.delivery.receive(relay({ seq: 2, reply: "_INBOX.next" }));
      await row.step(30_000);

      expect(seqs(row.handed)).toEqual([1, 1, 1, 1, 1, 1, 2]);
      expect(repliesTo(row.replies, "_INBOX.n")).toEqual(refusedPastBound("busy"));
      expect(row.logs.slice(-logged.length)).toEqual(logged);
    }
  });

  // The host's answer to the sender is the one word the sender gets of a message lost after its
  // `done`, so the client owns it: it asks again on the relay's steps until the host says the
  // answer went or was refused for good, and holds no frame for it.
  test("a frame refused past the bound: a host answer that fails twice is asked again until it goes, once, holding no frame after it", async () => {
    const { delivery, handed, hostAnswer, hostAnswered, logs, persisted, state, step } = setup();
    hostAnswer.results = ["again", "again", "done"];
    state.deliver = refusingFirst;
    delivery.receive(relay({ seq: 1, reply: "_INBOX.n", payload: frameOne }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.next" }));

    await step(30_000);
    expect(seqs(handed)).toEqual([1, 1, 1, 1, 1, 1, 2]);
    expect(hostAnswered).toEqual([1]);
    await step(1_000);
    expect(hostAnswered).toEqual([1, 1]);
    await step(2_000);
    expect(hostAnswered).toEqual([1, 1, 1]);
    await step(60_000);
    expect(hostAnswered).toEqual([1, 1, 1]);

    expect(persisted.at(-1)).not.toHaveProperty("owed");
    expect(logs.filter((line) => line.includes("host's answer"))).toEqual([
      "consumer delivery: the host's answer to undeliverable frame 1 did not reach its sender; it is asked again in 1000 ms",
      "consumer delivery: the host's answer to undeliverable frame 1 did not reach its sender; it is asked again in 2000 ms",
    ]);
  });

  test("a frame refused past the bound: a restored snapshot with an owed host answer asks it again, handing nothing", async () => {
    const first = setup();
    first.hostAnswer.results = ["again"];
    first.state.deliver = refusingFirst;
    first.delivery.receive(relay({ seq: 1, reply: "_INBOX.n", payload: frameOne }));
    await first.step(30_000);
    // The session leaves before its answer went: the next process owes it.
    first.delivery.close();
    await first.step(60_000);
    expect(first.hostAnswered).toEqual([1]);
    const stored = first.persisted.at(-1);
    expect(stored?.owed).toEqual([{ key: `${STREAM}:1`, subject: AGENT, data: frameOne }]);

    const second = setup();
    second.delivery.restore(
      ConsumerDeliverySnapshotSchema.parse(JSON.parse(JSON.stringify(stored)))
    );
    await second.settled();

    expect(second.hostAnswered).toEqual([1]);
    expect(second.handed).toEqual([]);
    expect(second.persisted.at(-1)).not.toHaveProperty("owed");
    expect(second.delivery.snapshot()).not.toHaveProperty("owed");
  });

  // Only a Dispatch delivery has a sender the host can answer, so only one is owed an answer: a
  // frame with none puts no bytes of its own into the snapshot the host stores for good.
  test("a frame refused past the bound: only a Dispatch delivery is owed the host's answer, and a frame with none stores no bytes and asks the host nothing", async () => {
    const peer = setup();
    peer.state.deliver = refusingFirst;
    peer.delivery.receive(relay({ seq: 1 }));
    await peer.step(30_000);
    await peer.settled();
    expect(peer.persisted).toEqual([
      { resume: { stream_id: STREAM, seq: 0 }, follows: {}, undeliverable: [`${STREAM}:1`] },
    ]);
    expect(peer.hostAnswered).toEqual([]);

    const person = setup();
    person.hostAnswer.results = ["again"];
    person.state.deliver = refusingFirst;
    person.delivery.receive(relay({ seq: 1, payload: dispatchMessage(1) }));
    await person.step(30_000);
    await person.settled();
    expect(person.persisted[0]?.owed).toEqual([
      { key: `${STREAM}:1`, subject: AGENT, data: dispatchMessage(1) },
    ]);
    expect(person.hostAnswered).toEqual([1]);
  });

  test("a frame refused past the bound: the owed host answers are kept to the latest, and one dropped is logged", async () => {
    const { delivery, handed, hostAnswer, logs, settled } = setup();
    hostAnswer.results = Array.from({ length: OWED_ANSWERS_KEPT + 1 }, () => "again");
    delivery.receive(relay({ seq: 1_000 }));
    handed[0]?.done();
    // Each frame below the one the host placed is undeliverable, and owes its host's answer.
    for (let seq = 1; seq <= OWED_ANSWERS_KEPT + 1; seq += 1) {
      delivery.receive(relay({ seq, payload: dispatchMessage(seq) }));
    }
    await settled();

    const owed = delivery.snapshot().owed ?? [];
    expect(OWED_ANSWERS_KEPT).toBe(64);
    expect(owed).toHaveLength(OWED_ANSWERS_KEPT);
    expect(owed[0]?.key).toBe(`${STREAM}:2`);
    expect(logs).toContain(
      "consumer delivery: dropped the owed host answer of undeliverable frame 1; the latest 64 are kept"
    );
  });

  // A copy of an undeliverable frame comes back only while its `done` has not reached the server,
  // which holds at most the session consumer's limit of unacked frames, so the keys kept are the
  // latest of that many.
  test("a frame refused past the bound: the undeliverable keys are kept to the latest 1,024", async () => {
    const { delivery, handed, settled } = setup();
    delivery.receive(relay({ seq: 5_000 }));
    handed[0]?.done();
    for (let seq = 1; seq <= UNDELIVERABLE_KEYS_KEPT + 1; seq += 1)
      delivery.receive(relay({ seq }));
    await settled();

    const keys = delivery.snapshot().undeliverable ?? [];
    expect(UNDELIVERABLE_KEYS_KEPT).toBe(1_024);
    expect(keys).toHaveLength(UNDELIVERABLE_KEYS_KEPT);
    expect(keys[0]).toBe(`${STREAM}:2`);
    expect(keys.at(-1)).toBe(`${STREAM}:${UNDELIVERABLE_KEYS_KEPT + 1}`);
  });

  test("a frame refused past the bound: a copy of it, also after a restored snapshot, is never handed", async () => {
    const first = setup();
    first.state.deliver = refusingFirst;
    first.delivery.receive(relay({ seq: 1, reply: "_INBOX.n", payload: frameOne }));
    await first.step(30_000);

    first.delivery.receive(relay({ seq: 1, delivered: 7, reply: "_INBOX.copy" }));
    await first.settled();
    expect(seqs(first.handed)).toEqual([1, 1, 1, 1, 1, 1]);
    expect(repliesTo(first.replies, "_INBOX.copy")).toEqual(["received", "undeliverable", "done"]);
    // A copy tells the session and the host nothing more.
    expect(first.failed).toHaveLength(1);
    expect(first.hostAnswered).toEqual([1]);

    // A new process restores what the host stored, through the schema it reads it back with.
    const second = setup();
    second.delivery.restore(
      ConsumerDeliverySnapshotSchema.parse(JSON.parse(JSON.stringify(first.persisted.at(-1))))
    );
    second.delivery.receive(relay({ seq: 1, delivered: 8, reply: "_INBOX.restored" }));
    await second.settled();
    expect(second.handed).toEqual([]);
    expect(repliesTo(second.replies, "_INBOX.restored")).toEqual([
      "received",
      "undeliverable",
      "done",
    ]);
    expect(second.failed).toEqual([]);
    expect(second.hostAnswered).toEqual([]);
  });

  // A controller defers a person's request during its start turn; one still deferred at the
  // bound is undeliverable like any refused frame, and the host answers the request's attempt.
  test("a frame refused past the bound: a startup deferral past the bound gets the host's answer", async () => {
    const { delivery, failed, handed, hostAnswered, replies, state, settled, step } = setup();
    state.deliver = (frame) => frame.nak("startup_deferral");
    delivery.receive(relay({ seq: 1, reply: "_INBOX.request", payload: frameOne }));

    await step(30_000);
    await settled();

    expect(seqs(handed)).toEqual([1, 1, 1, 1, 1, 1]);
    expect(repliesTo(replies, "_INBOX.request")).toEqual(refusedPastBound("startup_deferral"));
    expect(hostAnswered).toEqual([1]);
    expect(failed).toEqual([{ session: SESSION, eventID: "evt-1" }]);
  });

  test("a frame refused past the bound: one whose bytes name no envelope, or whose render throws, is undeliverable, and neither the session nor the host is told", async () => {
    const bare = setup();
    bare.state.deliver = refusingFirst;
    bare.delivery.receive(relay({ seq: 1, reply: "_INBOX.bare", payload: "not an envelope" }));
    await bare.step(30_000);
    expect(repliesTo(bare.replies, "_INBOX.bare")).toEqual(refusedPastBound("busy"));
    expect(bare.failed).toEqual([]);
    // No envelope names a sender, so the host is asked nothing either.
    expect(bare.hostAnswered).toEqual([]);
    expect(bare.logs.at(-1)).toBe(
      "consumer delivery: undeliverable frame 1 carries no envelope; the session is not told of it"
    );

    const unread = setup({
      render: () => {
        throw new Error("the frame's bytes could not be read");
      },
    });
    unread.state.deliver = refusingFirst;
    unread.delivery.receive(relay({ seq: 1, reply: "_INBOX.unread" }));
    await unread.step(30_000);
    expect(repliesTo(unread.replies, "_INBOX.unread")).toEqual(refusedPastBound("busy"));
    expect(unread.failed).toEqual([]);
    expect(unread.hostAnswered).toEqual([]);
    expect(unread.logs.at(-1)).toBe(
      "consumer delivery: undeliverable frame 1 could not be read to tell the session of it"
    );
  });
});

// Only a fault of the relay or of a hand-over sends a frame below one the host placed. Given to
// the host, it would land after a later message, which no agent can detect, so it is
// undeliverable. An edge listener holds GitHub events and gap-marked frames back on purpose, and
// GitHub keeps no order of its own, so those go to the host whenever they come.
describe("a frame below a placed frame", () => {
  test("a frame below a placed frame: one the client never saw is undeliverable and never handed", async () => {
    const { delivery, failed, handed, hostAnswered, logs, persisted, replies, settled } = setup();
    delivery.receive(relay({ seq: 2, reply: "_INBOX.placed" }));
    handed[0]?.done();

    delivery.receive(relay({ seq: 1, reply: "_INBOX.late", payload: dispatchMessage(1) }));
    await settled();

    expect(seqs(handed)).toEqual([2]);
    expect(repliesTo(replies, "_INBOX.late")).toEqual(["received", "undeliverable", "done"]);
    expect(failed).toEqual([{ session: SESSION, eventID: "evt-1" }]);
    expect(hostAnswered).toEqual([1]);
    expect(persisted).toEqual([
      {
        resume: { stream_id: STREAM, seq: 2 },
        follows: {},
        undeliverable: [`${STREAM}:1`],
        owed: [{ key: `${STREAM}:1`, subject: AGENT, data: dispatchMessage(1) }],
      },
      { resume: { stream_id: STREAM, seq: 2 }, follows: {}, undeliverable: [`${STREAM}:1`] },
    ]);
    expect(logs).toEqual([
      "consumer delivery: frame 1 is below frame 2, which the host placed; it is undeliverable",
    ]);
  });

  test("a frame below a placed frame: a GitHub event and a gap-marked frame go to the host", () => {
    const { delivery, handed, replies } = setup();
    delivery.receive(relay({ seq: 5, reply: "_INBOX.placed" }));
    handed[0]?.done();

    delivery.receive(
      relay({
        seq: 3,
        reply: "_INBOX.github",
        payload: JSON.stringify({ event_id: "evt-github", source: "github" }),
      })
    );
    handed[1]?.done();
    delivery.receive(relay({ seq: 4, gap: true, reply: "_INBOX.gap" }));
    handed[2]?.done();

    expect(seqs(handed)).toEqual([5, 3, 4]);
    expect(repliesTo(replies, "_INBOX.github")).toEqual(["received", "done"]);
    expect(repliesTo(replies, "_INBOX.gap")).toEqual(["received", "done"]);
  });

  test("a frame below a placed frame: a copy of a frame the host placed and answered is undeliverable, and tells nobody", async () => {
    const { delivery, failed, handed, hostAnswered, persisted, replies, settled } = setup();
    delivery.receive(relay({ seq: 1, reply: "_INBOX.first" }));
    handed[0]?.done();
    delivery.receive(relay({ seq: 2, reply: "_INBOX.second" }));
    handed[1]?.done();

    delivery.receive(relay({ seq: 1, delivered: 2, reply: "_INBOX.copy" }));
    await settled();

    expect(seqs(handed)).toEqual([1, 2]);
    expect(repliesTo(replies, "_INBOX.copy")).toEqual(["received", "undeliverable", "done"]);
    expect(failed).toEqual([]);
    expect(hostAnswered).toEqual([]);
    expect(persisted).toEqual([]);
  });

  // The keys of placed frames are kept to the latest 1,024, the most frames the server holds
  // unacked for a session, so a copy of an older one is no longer known as one the session has:
  // it is told as a frame below a placed one that the session never saw.
  test("a frame below a placed frame: the placed keys are kept to the latest 1,024, and a copy of an older one is told as a frame never seen", async () => {
    const { delivery, failed, handed, hostAnswered, replies, settled } = setup();
    expect(PLACED_KEYS_KEPT).toBe(1_024);
    for (let seq = 1; seq <= PLACED_KEYS_KEPT + 1; seq += 1) {
      delivery.receive(relay({ seq }));
      handed.at(-1)?.done();
    }

    delivery.receive(relay({ seq: 2, delivered: 2, reply: "_INBOX.kept" }));
    delivery.receive(
      relay({ seq: 1, delivered: 2, reply: "_INBOX.forgotten", payload: dispatchMessage(1) })
    );
    await settled();

    expect(handed).toHaveLength(PLACED_KEYS_KEPT + 1);
    expect(repliesTo(replies, "_INBOX.kept")).toEqual(["received", "undeliverable", "done"]);
    expect(repliesTo(replies, "_INBOX.forgotten")).toEqual(["received", "undeliverable", "done"]);
    // Only the copy whose key was let go is told as a frame the session never saw.
    expect(failed).toEqual([{ session: SESSION, eventID: "evt-1" }]);
    expect(hostAnswered).toEqual([1]);
  });

  test("a frame below a placed frame: one that arrived while a later frame was in the host's hands is undeliverable once that frame is placed", async () => {
    const { delivery, handed, hostAnswered, replies, state, settled } = setup();
    const placing = Promise.withResolvers<void>();
    state.deliver = (frame) => (frame.streamSeq === 2 ? placing.promise : undefined);
    delivery.receive(relay({ seq: 2, reply: "_INBOX.second" }));
    delivery.receive(relay({ seq: 1, reply: "_INBOX.first", payload: dispatchMessage(1) }));
    expect(seqs(handed)).toEqual([2]);

    placing.resolve();
    await settled();

    expect(seqs(handed)).toEqual([2]);
    expect(repliesTo(replies, "_INBOX.first")).toEqual(["received", "undeliverable", "done"]);
    expect(hostAnswered).toEqual([1]);
  });
});

// The client's delivery events - a refusal episode's end, a frame made undeliverable, and the
// answer to a late copy the session already took - each go through one recorder, which writes the
// log line and sends the reply bodies, and hands the event to `record`: a recorder of delivery
// stages added later changes that one place.
describe("delivery events", () => {
  test("each delivery event goes through the recorder once: an episode's end, a frame made undeliverable, and a late copy the session took", async () => {
    const episode = setup();
    let refusing = true;
    episode.state.deliver = (frame) => {
      if (refusing) frame.nak("switch");
    };
    episode.delivery.receive(relay({ seq: 1 }));
    refusing = false;
    await episode.step(1_000);
    expect(episode.recorded).toEqual([
      {
        kind: "episode_end",
        key: `${STREAM}:1`,
        end: "taken",
        refusedMs: 1_000,
        lastRefusalMs: 0,
        refusals: 1,
        classes: ["switch"],
      },
    ]);

    const late = setup();
    late.delivery.receive(relay({ seq: 3 }));
    late.handed[0]?.done();
    late.delivery.receive(relay({ seq: 2 }));
    await late.settled();
    expect(late.recorded).toEqual([
      { kind: "undeliverable", key: `${STREAM}:2`, cause: "late", below: 3 },
    ]);

    const copy = setup({ ledger: { delivered: (identity) => identity.event_id === "evt-1" } });
    copy.delivery.receive(relay({ seq: 5 }));
    copy.handed[0]?.done();
    copy.delivery.receive(relay({ seq: 1, delivered: 2, reply: "_INBOX.copy" }));
    expect(copy.recorded).toEqual([{ kind: "taken_copy", key: `${STREAM}:1`, answer: "done" }]);
    expect(repliesTo(copy.replies, "_INBOX.copy")).toEqual(["received", "done"]);

    // A frame refused past the bound is both: its episode ends, inside its undeliverable end, so
    // the summary reaches the listener before the frame's answer.
    const bound = setup();
    bound.state.deliver = refusingFirst;
    bound.delivery.receive(relay({ seq: 1 }));
    await bound.step(30_000);
    expect(bound.recorded).toEqual([
      {
        kind: "episode_end",
        key: `${STREAM}:1`,
        end: "undeliverable",
        refusedMs: 30_000,
        lastRefusalMs: 30_000,
        refusals: 6,
        classes: ["busy"],
      },
      { kind: "undeliverable", key: `${STREAM}:1`, cause: "bound", refusedMs: 30_000, refusals: 6 },
    ]);

    // A copy of a frame made undeliverable, and a late copy of one the host placed that no ledger
    // holds, are recorded too.
    bound.delivery.receive(relay({ seq: 1, delivered: 7 }));
    const placed = setup();
    placed.delivery.receive(relay({ seq: 1 }));
    placed.handed[0]?.done();
    placed.delivery.receive(relay({ seq: 2 }));
    placed.handed[1]?.done();
    placed.delivery.receive(relay({ seq: 1, delivered: 2 }));
    expect(bound.recorded.slice(2)).toEqual([
      { kind: "undeliverable", key: `${STREAM}:1`, cause: "given_up_copy" },
    ]);
    expect(placed.recorded).toEqual([
      { kind: "taken_copy", key: `${STREAM}:1`, answer: "undeliverable", below: 2 },
    ]);
  });
});

describe("versions", () => {
  // A relay of the previous build acts on `received`, `progress`, `done` and `nak`, and ignores
  // every other body. The `done` after `undeliverable` acks the frame there.
  test("previous relay: the done after undeliverable acks the frame once, also for a copy", async () => {
    const previousBuild: Record<string, true> = {
      received: true,
      progress: true,
      done: true,
      nak: true,
    };
    const seen = (replies: ReadonlyArray<readonly [string, Published]>, reply: string) =>
      repliesTo(replies, reply).filter((body) => previousBuild[body] === true);
    const { delivery, replies, state, step } = setup();
    state.deliver = refusingFirst;
    delivery.receive(relay({ seq: 1, reply: "_INBOX.n" }));
    await step(30_000);
    delivery.receive(relay({ seq: 1, delivered: 2, reply: "_INBOX.copy" }));

    expect(seen(replies, "_INBOX.n")).toEqual(["received", "progress", "done"]);
    expect(seen(replies, "_INBOX.copy")).toEqual(["received", "done"]);
  });
});

describe("hand-over", () => {
  // A new pod restarts the consumer at its ack floor and sends the held frame again, as its
  // first delivery, on a reply subject of its own. The copy joins the frame the client holds, so
  // the bound still counts from the first refusal, while the old pod relayed.
  test("clock across a hand-over: copies of a refused frame from a new pod keep the first refusal's clock", async () => {
    const { delivery, replies, state, step } = setup();
    state.deliver = refusingFirst;
    delivery.receive(relay({ seq: 1, reply: "_INBOX.pod-1" }));
    await step(2_000);
    delivery.receive(relay({ seq: 1, delivered: 1, reply: "_INBOX.pod-2" }));

    await step(27_999);
    expect(repliesTo(replies, "_INBOX.pod-2")).toEqual([
      "received",
      ...repeated(3, "refused:busy"),
      "progress",
    ]);
    await step(1);

    expect(repliesTo(replies, "_INBOX.pod-1")).toEqual(refusedPastBound("busy"));
    expect(repliesTo(replies, "_INBOX.pod-2")).toEqual([
      "received",
      ...repeated(3, "refused:busy"),
      "progress",
      "refused:busy",
      "refusal:undeliverable:30000:30000:6:busy",
      "undeliverable",
      "done",
    ]);
  });
});

// The client is the one place a refusal is known, and its reason with it: it holds a refused
// frame and gives it to the host again itself, so the listener sees no `nak` for the refusal.
// Each refusal goes to the listener as its class (`refused:<class>`). Each refusal episode is
// timed on the host's monotonic clock, written to the host's log, and summarized on the reply
// subjects of the frame that ends it, while that frame is still live at the relay.
describe("refusal episodes", () => {
  const tookLines = (logs: readonly string[]) =>
    logs.filter((line) => line.includes("could not take frames"));
  const summaries = (replies: ReadonlyArray<readonly [string, Published]>) =>
    replies.filter(([, body]) => body.startsWith("refusal:"));

  test("a host throw sends refused:busy and no nak, and the frame's placement on a later hand-off ends the episode there, before its done", async () => {
    const { delivery, handed, logs, replies, state, step } = setup();
    let refusing = true;
    state.deliver = () => (refusing ? Promise.reject(new Error("the host is busy")) : undefined);
    delivery.receive(relay({ seq: 1, reply: "_INBOX.busy" }));
    await step(0);
    await step(1_000);
    // The host returns from the frame without a throw: it took it, whenever it writes it.
    refusing = false;
    await step(2_000);
    expect(repliesTo(replies, "_INBOX.busy")).toEqual([
      "received",
      "refused:busy",
      "refused:busy",
      "refusal:taken:3000:1000:2:busy",
    ]);
    await step(500);
    handed.at(-1)?.done();

    expect(repliesTo(replies, "_INBOX.busy")).toEqual([
      "received",
      "refused:busy",
      "refused:busy",
      "refusal:taken:3000:1000:2:busy",
      "done",
    ]);
    expect(tookLines(logs)).toEqual([
      "consumer delivery: the host could not take frames for 3000 ms (refusals 2, classes busy, last refusal after 1000 ms, first frame 1, end taken)",
    ]);
  });

  test("a release places the frame: it ends the episode then, and the deliver's later return ends nothing more", async () => {
    const { delivery, handed, replies, state, settled, timers } = setup();
    const placing = Promise.withResolvers<void>();
    let refusing = true;
    state.deliver = () =>
      refusing ? Promise.reject(new Error("the host is busy")) : placing.promise;
    delivery.receive(relay({ seq: 1, reply: "_INBOX.placing" }));
    await settled();
    refusing = false;
    timers.advance(1_000);
    expect(summaries(replies)).toEqual([]);
    timers.advance(1_500);
    handed.at(-1)?.release();
    expect(repliesTo(replies, "_INBOX.placing")).toEqual([
      "received",
      "refused:busy",
      "refusal:taken:2500:0:1:busy",
    ]);
    placing.resolve();
    await settled();
    timers.advance(500);
    handed.at(-1)?.done();

    expect(repliesTo(replies, "_INBOX.placing")).toEqual([
      "received",
      "refused:busy",
      "refusal:taken:2500:0:1:busy",
      "done",
    ]);
  });

  test("the host's own done ends the episode when it comes before its deliver resolves", async () => {
    const { delivery, handed, replies, state, settled, timers } = setup();
    const placing = Promise.withResolvers<void>();
    let refusing = true;
    state.deliver = () =>
      refusing ? Promise.reject(new Error("the host is busy")) : placing.promise;
    delivery.receive(relay({ seq: 1, reply: "_INBOX.written" }));
    await settled();
    refusing = false;
    timers.advance(1_000);
    timers.advance(1_500);
    handed.at(-1)?.done();
    placing.resolve();
    await settled();

    expect(repliesTo(replies, "_INBOX.written")).toEqual([
      "received",
      "refused:busy",
      "refusal:taken:2500:0:1:busy",
      "done",
    ]);
  });

  // A frame the host placed and answers `done` only later (a command that runs, a side question)
  // ended its own episode at its placement. A refusal of a later frame meanwhile opens another
  // episode, which that late `done` must not end.
  test("a placed frame's later done ends no episode a later refusal opened", async () => {
    const { delivery, handed, replies, state, settled, step } = setup();
    let refusing = false;
    state.deliver = (frame) =>
      frame.streamSeq === 2 && refusing ? Promise.reject(new Error("the host is busy")) : undefined;
    delivery.receive(relay({ seq: 1, reply: "_INBOX.placed" }));
    const placedFrame = handed.at(-1);
    refusing = true;
    delivery.receive(relay({ seq: 2, reply: "_INBOX.refused" }));
    await settled();
    await step(500);
    placedFrame?.done();
    expect(summaries(replies)).toEqual([]);

    refusing = false;
    await step(500);

    expect(repliesTo(replies, "_INBOX.placed")).toEqual(["received", "done"]);
    expect(summaries(replies)).toEqual([["_INBOX.refused", "refusal:taken:1000:0:1:busy"]]);
  });

  test("an undeliverable frame ends its episode as undeliverable, on its reply subjects before that word, and the frame after it ends nothing", async () => {
    const { delivery, handed, logs, replies, state, step } = setup();
    state.deliver = refusingFirst;
    delivery.receive(relay({ seq: 1, reply: "_INBOX.n" }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.next" }));
    await step(30_000);
    handed.at(-1)?.done();

    expect(repliesTo(replies, "_INBOX.n")).toEqual(refusedPastBound("busy"));
    expect(repliesTo(replies, "_INBOX.next")).toEqual(heldPastBound);
    expect(tookLines(logs)).toEqual([
      "consumer delivery: the host could not take frames for 30000 ms (refusals 6, classes busy, last refusal after 30000 ms, first frame 1, end undeliverable)",
    ]);
  });

  test("a copy of an undeliverable frame and a frame after the close send no refused body", async () => {
    const { delivery, replies, state, step } = setup();
    state.deliver = refusingFirst;
    delivery.receive(relay({ seq: 1, reply: "_INBOX.n" }));
    await step(30_000);
    delivery.receive(relay({ seq: 1, delivered: 2, reply: "_INBOX.copy" }));
    delivery.close();
    delivery.receive(relay({ seq: 2, reply: "_INBOX.after-close" }));

    expect(repliesTo(replies, "_INBOX.copy")).toEqual(["received", "undeliverable", "done"]);
    expect(repliesTo(replies, "_INBOX.after-close")).toEqual(["nak"]);
  });

  test("a host's nak before placement sends refused:<class> on each reply subject of its frame, and no nak", async () => {
    const { delivery, handed, replies, state, step } = setup();
    const first = Promise.withResolvers<void>();
    state.deliver = () => first.promise;
    delivery.receive(relay({ seq: 1, reply: "_INBOX.first" }));
    delivery.receive(relay({ seq: 1, delivered: 2, reply: "_INBOX.again" }));
    const before = replies.length;
    handed[0]?.nak("switch");

    expect(replies.slice(before)).toEqual([
      ["_INBOX.first", "refused:switch"],
      ["_INBOX.again", "refused:switch"],
    ]);
    // The host's return from the hand-off it refused places nothing.
    state.deliver = () => undefined;
    first.resolve();
    await step(999);
    expect(replies.slice(before)).toHaveLength(2);
    await step(1);
    expect(replies.slice(before)).toEqual([
      ["_INBOX.first", "refused:switch"],
      ["_INBOX.again", "refused:switch"],
      ["_INBOX.first", "refusal:taken:1000:0:1:switch"],
      ["_INBOX.again", "refusal:taken:1000:0:1:switch"],
    ]);
  });

  // Refused at 0, 1, 3, 7, 15 and 30 s, the last hand-off at the bound: six refusals, one of each
  // class.
  test("an episode's classes are listed once each in the fixed order, and a nak naming none is other", async () => {
    const { delivery, replies, state, step } = setup();
    const naks = [undefined, "startup_deferral", "claim_release", "shutdown", "switch"] as const;
    let handOffs = 0;
    state.deliver = (frame) => {
      const refusal = naks[handOffs];
      handOffs += 1;
      if (handOffs > naks.length) throw new Error("the host is busy");
      frame.nak(refusal);
    };
    delivery.receive(relay({ seq: 1, reply: "_INBOX.n" }));
    await step(30_000);

    expect(repliesTo(replies, "_INBOX.n")).toEqual([
      "received",
      "refused:other",
      "refused:startup_deferral",
      "refused:claim_release",
      "refused:shutdown",
      "refused:switch",
      // The frame is held past the 20 s heartbeat, which goes on while it waits.
      "progress",
      "refused:busy",
      "refusal:undeliverable:30000:30000:6:busy+switch+shutdown+claim_release+startup_deferral+other",
      "undeliverable",
      "done",
    ]);
  });

  test("a frame answered done without reaching the host does not end the episode", async () => {
    const { delivery, replies, settled, state, step } = setup({
      ledger: { delivered: (identity) => identity.event_id === "evt-3" },
    });
    let refusing = true;
    state.deliver = () => (refusing ? Promise.reject(new Error("the host is busy")) : undefined);
    delivery.receive(relay({ seq: 1, reply: "_INBOX.refused" }));
    await settled();
    await step(500);
    // Not followed, and already written: each is answered done by the relay itself.
    delivery.receive(relay({ seq: 2, subject: ISSUE, reply: "_INBOX.unfollowed" }));
    delivery.receive(relay({ seq: 3, reply: "_INBOX.written" }));
    expect(repliesTo(replies, "_INBOX.unfollowed")).toEqual(["received", "done"]);
    expect(repliesTo(replies, "_INBOX.written")).toEqual(["received", "done"]);

    refusing = false;
    await step(500);

    expect(summaries(replies)).toEqual([["_INBOX.refused", "refusal:taken:1000:0:1:busy"]]);
  });

  test("each nak of close sends refused:<class> just before it, and the closed summary goes before the first frame's", async () => {
    const { delivery, logs, replies, state, settled, timers } = setup();
    const placing = Promise.withResolvers<void>();
    let refusing = true;
    state.deliver = () =>
      refusing ? Promise.reject(new Error("the host is busy")) : placing.promise;
    delivery.receive(relay({ seq: 1, reply: "_INBOX.held" }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.queued" }));
    await settled();
    // The host is at the first frame again when the relay closes: the second waits behind it.
    refusing = false;
    timers.advance(1_000);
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
    // The host returning from a frame the close answered places nothing.
    placing.resolve();
    await settled();
    expect(replies).toHaveLength(before + 5);
  });

  // A nak after the placement opens an episode and leaves no frame held.
  test("closing with an episode open and no frame left to nak writes its line and sends no summary", () => {
    const { delivery, handed, logs, replies, timers } = setup();
    delivery.receive(relay({ seq: 1 }));
    handed[0]?.nak("claim_release");
    timers.advance(2_000);
    const before = replies.length;

    delivery.close();

    expect(replies).toHaveLength(before);
    expect(tookLines(logs)).toEqual([
      "consumer delivery: the host could not take frames for 2000 ms (refusals 1, classes claim_release, last refusal after 0 ms, first frame 1, end closed)",
    ]);
  });

  test("closing with no episode open and a frame still held is one refusal of 0 ms, as switch unless named", async () => {
    const { delivery, replies, state, settled } = setup();
    const placing = Promise.withResolvers<void>();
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
    const { clock, delivery, replies, state, settled, timers } = setup({
      monotonic: () => steady.now,
    });
    let refusing = true;
    state.deliver = () => (refusing ? Promise.reject(new Error("the host is busy")) : undefined);
    delivery.receive(relay({ seq: 1, reply: "_INBOX.taken" }));
    await settled();
    // The wall clock steps an hour ahead, as a time correction steps it, while 1.5 s pass.
    clock.now += 3_600_000;
    steady.now += 1_500;
    refusing = false;
    timers.advance(0);

    expect(summaries(replies)).toEqual([["_INBOX.taken", "refusal:taken:1500:0:1:busy"]]);
  });

  test("an episode longer than ten digits of milliseconds reads 9999999999", async () => {
    const steady = { now: 0 };
    const { delivery, replies, state, settled, timers } = setup({ monotonic: () => steady.now });
    let refusing = true;
    state.deliver = () => (refusing ? Promise.reject(new Error("the host is busy")) : undefined);
    delivery.receive(relay({ seq: 1, reply: "_INBOX.taken" }));
    await settled();
    steady.now += 20_000_000_000;
    refusing = false;
    timers.advance(1_000);

    expect(summaries(replies)).toEqual([["_INBOX.taken", "refusal:taken:9999999999:0:1:busy"]]);
  });

  test("an episode clock that steps back reads 0 ms, never a negative time", async () => {
    const steady = { now: 50_000 };
    const { delivery, replies, state, settled, timers } = setup({ monotonic: () => steady.now });
    let refusing = true;
    state.deliver = () => (refusing ? Promise.reject(new Error("the host is busy")) : undefined);
    delivery.receive(relay({ seq: 1, reply: "_INBOX.taken" }));
    await settled();
    steady.now -= 5_000;
    refusing = false;
    timers.advance(1_000);

    expect(summaries(replies)).toEqual([["_INBOX.taken", "refusal:taken:0:0:1:busy"]]);
  });

  test("a publish that throws on a refused body or a summary keeps the answer after it and the frames after it", async () => {
    const { delivery, handed, logs, replies, state, settled, step } = setup({
      refusePublish: (body) => body.startsWith("refused:") || body.startsWith("refusal:"),
    });
    let refusing = true;
    state.deliver = (frame) => {
      if (frame.streamSeq === 1 && refusing) frame.nak("switch");
    };
    delivery.receive(relay({ seq: 1, reply: "_INBOX.refused" }));
    refusing = false;
    await step(1_000);
    handed[1]?.done();
    delivery.receive(relay({ seq: 2, reply: "_INBOX.placed" }));
    handed[2]?.done();
    const placing = Promise.withResolvers<void>();
    state.deliver = () => placing.promise;
    delivery.receive(relay({ seq: 3, reply: "_INBOX.held" }));
    delivery.close("shutdown");
    placing.resolve();
    await settled();

    expect(seqs(handed)).toEqual([1, 1, 2, 3]);
    expect(repliesTo(replies, "_INBOX.refused")).toEqual(["received", "done"]);
    expect(repliesTo(replies, "_INBOX.placed")).toEqual(["received", "done"]);
    expect(repliesTo(replies, "_INBOX.held")).toEqual(["received", "nak"]);
    expect(logs.filter((line) => line.endsWith(" failed"))).toEqual([
      "consumer delivery: reply refused:switch failed",
      "consumer delivery: reply refusal:taken:1000:0:1:switch failed",
      "consumer delivery: reply refusal:closed:0:0:1:shutdown failed",
      "consumer delivery: reply refused:shutdown failed",
    ]);
  });

  test("a host log that throws on the episode line keeps the summary, the answer and the frames after it", async () => {
    const { delivery, handed, replies, state, step } = setup({
      refuseLog: (message) => message.includes("could not take frames"),
    });
    let refusing = true;
    state.deliver = (frame) => {
      if (frame.streamSeq === 1 && refusing) frame.nak("switch");
    };
    delivery.receive(relay({ seq: 1, reply: "_INBOX.taken" }));
    refusing = false;
    await step(1_000);
    handed[1]?.done();
    delivery.receive(relay({ seq: 2, reply: "_INBOX.next" }));

    expect(repliesTo(replies, "_INBOX.taken")).toEqual([
      "received",
      "refused:switch",
      "refusal:taken:1000:0:1:switch",
      "done",
    ]);
    expect(seqs(handed)).toEqual([1, 1, 2]);
    expect(repliesTo(replies, "_INBOX.next")).toEqual(["received"]);
  });

  // Control: the rows above pass only where a refusal happened, and this one shows a run the host
  // never refused, its close included, leaves no line and sends no refused body or summary.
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
    const first = Promise.withResolvers<void>();
    state.deliver = (frame) => (frame.streamSeq === 1 ? first.promise : undefined);

    delivery.receive(relay({ seq: 1 }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.2" }));
    delivery.receive(relay({ seq: 3 }));

    expect(seqs(handed)).toEqual([1]);
    // The later frames' receipts did not wait for the first.
    expect(repliesTo(replies, "_INBOX.2")).toEqual(["received"]);

    first.resolve();
    await settled();

    expect(seqs(handed)).toEqual([1, 2, 3]);
  });

  test("keeps the first monotonic receipt stamp while a frame waits behind another", async () => {
    const { delivery, handed, state, settled } = setup();
    const first = Promise.withResolvers<void>();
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

      monotonicMs = 40;
      first.resolve();
      await settled();

      expect(seqs(handed)).toEqual([1, 2]);
      expect(handed[1]?.receivedAtMonotonicMs).toBe(20);
    } finally {
      now.mockRestore();
    }
  });

  test("a released side question does not hold the next frame", async () => {
    const { delivery, handed, replies, state, settled } = setup();
    const modelCall = Promise.withResolvers<void>();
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

    // The process restarts; the relay restarts at the ack floor and sends the frame again.
    const after = deliveryLedger(clock);
    after.restore(persisted.snapshot ?? { ledger: [] });
    const second = setup({ clock, ledger: after });
    second.delivery.receive(relay({ seq: 7, delivered: 2, reply: "_INBOX.7b" }));
    second.delivery.receive(relay({ seq: 8, reply: "_INBOX.8" }));

    expect(repliesTo(second.replies, "_INBOX.7b")).toEqual(["received", "done"]);
    expect(seqs(second.handed)).toEqual([8]);
  });

  // The receive-side guard, which runs first and is the one a reader takes for the protection,
  // held by a row of its own: dropping it alone reds nothing otherwise, because the pump's own
  // guard catches the repeat before the hand-off (measured by the tester: 47 pass / 0 fail with
  // only the receive-side guard gone). What the receive-side guard decides on its own is when
  // the repeat is answered: a frame the ledger already holds is answered and its sequence passed
  // over as it arrives, rather than queued behind whatever the host is still working on. A
  // restart at the ack floor hands back everything above the floor at once, so a session with
  // one slow frame in its host would otherwise hold the server's answers for all of them.
  test("answers a frame the ledger holds as it arrives, not behind the frame the host still holds", async () => {
    const written = new Set(["evt-2"]);
    const { delivery, handed, replies, state, settled } = setup({
      ledger: { delivered: (frame) => frame.event_id !== undefined && written.has(frame.event_id) },
    });
    const working = Promise.withResolvers<void>();
    state.deliver = (frame) => (frame.streamSeq === 1 ? working.promise : undefined);
    // `settled` waits on every hand-off the host started, and this row holds one open on
    // purpose, so it waits on the microtasks of its own sends instead until that frame is let go.
    const quiet = async () => {
      for (let tick = 0; tick < 5; tick += 1) await Promise.resolve();
    };

    delivery.receive(relay({ seq: 1, reply: "_INBOX.slow" }));
    await quiet();
    // The host is still holding frame 1, so nothing else may be handed over.
    expect(seqs(handed)).toEqual([1]);

    delivery.receive(relay({ seq: 2, eventID: "evt-2", reply: "_INBOX.held" }));
    await quiet();

    // Answered while the host is still busy, and never queued behind it.
    expect(repliesTo(replies, "_INBOX.held")).toEqual(["received", "done"]);
    expect(seqs(handed)).toEqual([1]);

    working.resolve();
    await settled();
    expect(seqs(handed)).toEqual([1]);
  });

  // The architect's ship condition for the ack-floor change, driven at the recipient rather than
  // at the stream. A frame this session placed and has not answered yet (work after its
  // placement still runs) sits unacked below frames it took and acked, so the server's contiguous
  // ack floor stays under it, and a restart at that floor hands back all three: the unanswered
  // frame and the two acked ones (measured on a real nats-server by the tester: [1 2 3] with
  // AckFloor 0, Delivered 3, NumAckPending 1). What may not happen is a person being shown one of
  // those messages twice, and this is where that is decided: the ledger's record survives the
  // restart through the host's snapshot, so the repeats are answered `done` and handed to nobody,
  // and only the frame the session left unanswered comes back.
  test("a restart that hands back frames above an unanswered one shows the recipient none of them again", async () => {
    const clock = { now: T0 };
    const persisted: { snapshot?: LedgerSnapshot } = {};
    const before = deliveryLedger(clock, persisted);
    const first = setup({ clock, ledger: before });
    first.state.deliver = async (frame) => {
      // The host placed the first frame, and the work after its placement never ends here.
      if (frame.streamSeq === 1) {
        frame.release();
        return;
      }
      await before.recordDelivered({ event_id: `evt-${frame.streamSeq}` });
      frame.done();
    };
    first.delivery.receive(relay({ seq: 1, reply: "_INBOX.unanswered" }));
    first.delivery.receive(relay({ seq: 2, reply: "_INBOX.2" }));
    first.delivery.receive(relay({ seq: 3, reply: "_INBOX.3" }));
    await first.settled();
    first.delivery.close("shutdown");

    expect(repliesTo(first.replies, "_INBOX.unanswered")).toEqual([
      "received",
      "refusal:closed:0:0:1:shutdown",
      "refused:shutdown",
      "nak",
    ]);
    expect(repliesTo(first.replies, "_INBOX.2")).toEqual(["received", "done"]);
    expect(repliesTo(first.replies, "_INBOX.3")).toEqual(["received", "done"]);

    // The restart at the ack floor, which stands below the unanswered frame: the server hands
    // back every message above that floor, the two acked ones included.
    const after = deliveryLedger(clock);
    after.restore(persisted.snapshot ?? { ledger: [] });
    const second = setup({ clock, ledger: after });
    second.state.deliver = (frame) => frame.done();
    for (const [seq, delivered, reply] of [
      [1, 2, "_INBOX.again-1"],
      [2, 2, "_INBOX.again-2"],
      [3, 2, "_INBOX.again-3"],
    ] as const) {
      second.delivery.receive(relay({ seq, delivered, reply }));
      await second.settled();
    }

    // What the recipient saw: the unanswered frame alone, and the two it had already been shown
    // were answered to the server without ever reaching the host.
    expect(seqs(second.handed)).toEqual([1]);
    expect(repliesTo(second.replies, "_INBOX.again-1")).toEqual(["received", "done"]);
    expect(repliesTo(second.replies, "_INBOX.again-2")).toEqual(["received", "done"]);
    expect(repliesTo(second.replies, "_INBOX.again-3")).toEqual(["received", "done"]);
  });

  test("a copy written while it waited in the queue is answered done when its turn comes", async () => {
    const written = new Set<string>();
    const { delivery, handed, replies, state, settled } = setup({
      ledger: { delivered: (frame) => frame.event_id !== undefined && written.has(frame.event_id) },
    });
    const first = Promise.withResolvers<void>();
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

  // The listener repeats a frame its session received but had not written when the relaying
  // pod's term ended (cmd/listener/README.md, "When a session can see a message twice"): the
  // successor restarts the session's consumer at its ack floor and publishes that message again,
  // on a reply inbox of its own. The host writes it once either way - the copy that arrives
  // while the write runs joins the frame still held, and the one that arrives after it is
  // dropped as already written - and every inbox is answered, so no copy waits out an ack wait.
  //
  // What this row guards: it fails with the held-redelivery join removed (the second copy is
  // handed over a second time), and with both already-written checks removed (the third copy
  // is). The receive-time check alone is redundant with the queue-time one: a copy the
  // receive-time check would have dropped is dropped at its turn in the queue instead, so
  // removing that one alone leaves the row green.
  test("a copy of a frame received but not yet written is written once and answered on every inbox", async () => {
    const clock = { now: T0 };
    const ledger = deliveryLedger(clock);
    const writes: number[] = [];
    const { delivery, handed, replies, state, settled } = setup({ clock, ledger });
    const write = Promise.withResolvers<void>();
    state.deliver = async (frame) => {
      // The host has the frame and writes it in its own time, letting the next one through.
      frame.release();
      await write.promise;
      writes.push(frame.streamSeq);
      await ledger.recordDelivered({ event_id: `evt-${frame.streamSeq}` });
      frame.done();
    };

    delivery.receive(relay({ seq: 9, reply: "_INBOX.9" }));
    expect(seqs(handed)).toEqual([9]);
    expect(repliesTo(replies, "_INBOX.9")).toEqual(["received"]);

    // The successor's relay sends the same stored message again while the write is still running.
    delivery.receive(relay({ seq: 9, delivered: 2, reply: "_INBOX.9b" }));
    expect(seqs(handed)).toEqual([9]);
    expect(repliesTo(replies, "_INBOX.9b")).toEqual(["received"]);

    write.resolve();
    await settled();
    expect(repliesTo(replies, "_INBOX.9")).toEqual(["received", "done"]);
    expect(repliesTo(replies, "_INBOX.9b")).toEqual(["received", "done"]);

    // And once more after the write finished with done: the ledger says the message is written.
    delivery.receive(relay({ seq: 9, delivered: 3, reply: "_INBOX.9c" }));
    await settled();

    expect(seqs(handed)).toEqual([9]);
    expect(writes).toEqual([9]);
    expect(repliesTo(replies, "_INBOX.9c")).toEqual(["received", "done"]);
  });

  // The listener publishes a run of a repository's default branch twice: its default-branch copy
  // first, on a topic that names the run's event, then its workflow envelope, with one event id
  // and one dedupe key between them (GithubEnvelopes in packages/envoy/internal/contracts). The two
  // are two stored messages, so the listener relays a session that follows both topics two frames
  // of two stream sequences; the session's ledger, which keys a written frame by its event id and
  // its dedupe key, is what writes the run once, on the copy's topic. The second frame is answered
  // done and reaches no host.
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
      relay({ seq: 41, subject: copy, payload: stored(copy), reply: "_INBOX.copy" })
    );
    await settled();
    delivery.receive(
      relay({ seq: 42, subject: workflow, payload: stored(workflow), reply: "_INBOX.workflow" })
    );
    await settled();

    expect(handed.map((frame) => [frame.streamSeq, frame.subject])).toEqual([[41, copy]]);
    expect(repliesTo(replies, "_INBOX.copy")).toEqual(["received", "done"]);
    expect(repliesTo(replies, "_INBOX.workflow")).toEqual(["received", "done"]);
  });
});

describe("follow filter", () => {
  test("a frame on a subject the session does not follow is answered done and dropped", () => {
    const { delivery, handed, replies } = setup();
    delivery.receive(relay({ seq: 1, subject: ISSUE, reply: "_INBOX.1" }));

    expect(repliesTo(replies, "_INBOX.1")).toEqual(["received", "done"]);
    expect(handed).toEqual([]);
  });

  test("a frame stored before its topic was followed is dropped; one stored after is shown", () => {
    const { delivery, handed, replies, clock } = setup();
    clock.now = T0 + 10 * MINUTE;
    delivery.setFollowed([ISSUE_TOPIC]);

    delivery.receive(relay({ seq: 1, subject: ISSUE, storedAt: T0, reply: "_INBOX.1" }));
    delivery.receive(
      relay({ seq: 2, subject: ISSUE, storedAt: T0 + 10 * MINUTE - FOLLOW_CLOCK_ALLOWANCE_MS })
    );
    delivery.receive(relay({ seq: 3, subject: ISSUE, storedAt: T0 + 11 * MINUTE }));
    // The base subject of a `.>` follow is followed too.
    delivery.receive(
      relay({ seq: 4, subject: "notifications.dispatch.issue.INFRA-1", storedAt: T0 + 11 * MINUTE })
    );

    expect(repliesTo(replies, "_INBOX.1")).toEqual(["received", "done"]);
    expect(seqs(handed)).toEqual([2, 3, 4]);
  });

  test("the agent subject is always taken, whenever it was stored", () => {
    const { delivery, handed } = setup();
    delivery.receive(relay({ seq: 1, subject: AGENT, storedAt: T0 - 60 * MINUTE }));

    expect(seqs(handed)).toEqual([1]);
  });

  // A message name the rename moves has two forms while every reader takes both
  // (dispatch://INFRA-3862): the listener's filters carry both, so this client, the last reader
  // of a frame, must take a frame in either form of a topic the session follows. One that
  // compares the spellings as they are drops every event of a session that followed the other
  // form, and drops it in silence: the frame is answered `done` and the resume point passes it.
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

  // The session's own inbox in either form is its own, whenever it was stored, as the old form
  // always was; another session's inbox in either form is not, so the rename widens no reach.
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

    // A nak leaves the frame unwritten: the point stays below it.
    delivery.receive(relay({ seq: 9 }));
    handed[2]?.nak();
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 8 });
  });

  test("a snapshot restores the point, and the registration carries it with the epoch", () => {
    const { delivery, handed, clock } = setup();
    delivery.receive(relay({ seq: 11 }));
    handed[0]?.done();
    const restarted = setup({ clock });

    restarted.delivery.restore(delivery.snapshot());

    expect(restarted.delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 11 });
    expect(restarted.delivery.registration()).toEqual({
      consumer: true,
      epoch: restarted.delivery.epoch().id,
      resume: { stream_id: STREAM, seq: 11 },
    });
    expect(setup().delivery.registration()).not.toHaveProperty("resume");
  });

  // The floor a registration answer leaves: the start the listener created the session's
  // consumer at, less one. A consumer delivers nothing below its own start, so a session that
  // has received nothing still holds a point, and comes back where that consumer began rather
  // than at the stream's end.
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
    // `answered` persists, so the floor is in the transcript at once.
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
    delivery.restore({ resume: { stream_id: "stream-old", seq: 90 }, follows: {} });

    const consumer = {
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      gap: false,
    } as const;
    delivery.answered(consumer);
    delivery.answered(consumer);

    expect(gaps.map((notice) => notice.kind)).toEqual(["stream_recreated"]);
    expect(delivery.resumePoint()).toBeUndefined();
  });

  // The floor a registration answer leaves is the whole point of a session that has received
  // nothing (`answered`), and `written` holds it like a sequence the session wrote: a frame of
  // another stream says the stream that floor stands on was replaced, so what the session asked
  // to resume from is gone and the notice is true of it.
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

  // The listener starts the relay before it writes the registration's answer, and the relay's
  // frames come over NATS apart from that HTTP answer, so the first frame of the stream that
  // replaced the one the session resumed on can arrive before the answer naming it. The
  // replacement is still told, once.
  test("a frame from another stream than the resume point's, before the answer, is told once", () => {
    const { delivery, gaps } = setup();
    delivery.restore({ resume: { stream_id: "stream-old", seq: 9 }, follows: {} });

    delivery.registration();
    delivery.receive(relay({ seq: 1, streamID: "stream-new" }));
    delivery.answered({
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: "stream-new",
      gap: false,
    });
    delivery.receive(relay({ seq: 2, streamID: "stream-new" }));

    expect(gaps.map((notice) => notice.kind)).toEqual(["stream_recreated"]);
  });

  test("a frame from the resume point's own stream, before the answer, tells nothing", () => {
    const { delivery, gaps } = setup();
    delivery.restore({ resume: { stream_id: "stream-old", seq: 9 }, follows: {} });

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
});

describe("what the registration resumes at", () => {
  test("nothing before the session has taken a frame: the registration carries no resume point", () => {
    const { delivery } = setup();

    expect(delivery.registration()).not.toHaveProperty("resume");
  });

  test("the session's own resume point once it has taken a frame", () => {
    const { delivery, handed } = setup();
    delivery.receive(relay({ seq: 20 }));
    handed[0]?.done();

    expect(delivery.registration().resume).toEqual({ stream_id: STREAM, seq: 20 });
  });

  // A removal the stream kept while the session was away must not close a topic the session
  // followed again since (`closeReplayedRemoval`).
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

  // A snapshot an earlier build stored has no list of undeliverable frames, and one that holds
  // none is stored as an earlier build stored it, so either build reads what the other wrote.
  test("a snapshot with no undeliverable frames restores and is stored without the list", () => {
    const restored = ConsumerDeliverySnapshotSchema.parse({
      resume: { stream_id: STREAM, seq: 3 },
      follows: {},
    });
    const { delivery, handed } = setup();
    delivery.restore(restored);
    delivery.receive(relay({ seq: 4 }));

    expect(seqs(handed)).toEqual([4]);
    expect(delivery.snapshot()).toEqual({ resume: { stream_id: STREAM, seq: 3 }, follows: {} });
  });
});
