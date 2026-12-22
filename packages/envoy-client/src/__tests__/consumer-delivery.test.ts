import { describe, expect, spyOn, test } from "bun:test";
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
  FOLLOW_CLOCK_ALLOWANCE_MS,
  RELAY_PROGRESS_INTERVAL_MS,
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

/** Intervals that fire as the fake clock moves. */
function fakeTimers(clock: { now: number }) {
  const running = new Set<{ readonly ms: number; next: number; readonly run: () => void }>();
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
  /** Every notice the give-up path started, which `settled` waits on. */
  const notices: Promise<unknown>[] = [];
  // What the ledger answers a notice with: whether anybody was told. A session the host has left
  // is told nothing, and the relay must then leave the frame on the stream.
  const notice = { told: true, rejectWith: undefined as Error | undefined };
  const logs: string[] = [];
  // The snapshots the host was asked to write.
  const persisted: ConsumerDeliverySnapshot[] = [];
  const state = {
    deliver: (_frame: ConsumerFrame): void | Promise<void> => undefined,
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
      gap: (notice) => gaps.push(notice),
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
          // A ledger of this repository never rejects; a host may pass one of its own, and the
          // relay must keep the frame for it rather than ack a give-up it knows nothing about.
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
  /** Waits until every hand-off the host started has finished, those they let go included, and
   *  then waits on the notices the give-up path started: the relay answers a frame it gave up on
   *  only once the ledger has said whether anybody was told (`failed`), so a row reading that
   *  answer waits on the notice itself rather than on a count of microtasks. */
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

  test("nak once, and no reply after it", () => {
    const { delivery, replies, handed, timers } = setup();
    delivery.receive(relay({ seq: 1, reply: "_INBOX.1" }));

    handed[0]?.nak();
    handed[0]?.done();
    timers.advance(3 * RELAY_PROGRESS_INTERVAL_MS);

    expect(repliesTo(replies, "_INBOX.1")).toEqual(["received", "refused:other", "nak"]);
  });

  // The attempt limit is of this host's own failures of one frame, counted across the frame's
  // deliveries, so three failures here are three throws and not three arrivals.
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
    // Each failure is logged: the two that come again, and the one that gives up on it.
    expect(logs).toEqual([
      "consumer delivery: frame 1 failed; it comes again",
      "consumer delivery: frame 1 failed; it comes again",
      "consumer delivery: frame 1 failed and does not come again; its session gets the notice",
    ]);
  });

  // The consumer's `delivered` rises with deliveries that are no failure of this host at all: a
  // claim the session released, a frame that arrived while the host was switching, and each nak a
  // give-up itself answers. A session that comes back to a frame delivered many times before must
  // still get its three attempts, or its first stumble is its last.
  test("counts this host's own failures, not the deliveries the server has made", async () => {
    const { delivery, logs, replies, failed, state, settled } = setup();
    state.deliver = () => Promise.reject(new Error("render failed"));

    delivery.receive(relay({ seq: 1, delivered: 7, reply: "_INBOX.back-1" }));
    await settled();
    delivery.receive(relay({ seq: 1, delivered: 8, reply: "_INBOX.back-2" }));
    await settled();

    // Two failures of this host, so no notice yet whatever the server's count says.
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

  // A frame the host took, having failed it before, leaves nothing behind it: its next trouble
  // starts at the first attempt again, so a session that stumbles once an hour never gives up.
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
    // The host returned from it without a throw: that ends the refusal episode its two failures
    // opened, while the frame is still live at the relay.
    expect(repliesTo(replies, "_INBOX.taken")).toEqual(["received", "refusal:taken:0:0:2:busy"]);
    // The host answers the frame it took, which settles it and forgets its trouble.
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

  // The silent loss this change exists to prevent: `done` takes the frame off the consumer, so a
  // give-up nobody was told of would leave the message nowhere - not in the transcript, not in the
  // ledger, and, with the replay sweep gone, not on any later read of the stream. The relay holds
  // it instead, and the stream keeps it for whoever takes this session next.
  test("a give-up the ledger reported to nobody goes back to the stream rather than being acked", async () => {
    const { delivery, logs, notice, replies, failed, state, settled } = setup();
    state.deliver = () => Promise.reject(new Error("render failed"));
    // The host has moved to another session, so the ledger shows the notice to nobody.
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

    // The frame is not written either: nothing below it is settled, so the resume point stays
    // under it and the session that takes it next is shown it.
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 0 });
  });

  // A frame whose bytes name no envelope can never be reported, and a frame sent again would fail
  // the same way, so it is the one give-up that is still acked.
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

  // `renderInbound` answers bytes it cannot read with no envelope, so only a defect inside the
  // renderer throws, and the host, which renders the frame too, would throw on it on every
  // delivery. Read as a deliberate drop, such a frame would be acked away under a line saying it
  // names no envelope, and the message would be nowhere. It goes back to the stream instead,
  // under its own line.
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

  // A ledger of this repository never rejects, and a host may pass one of its own: a notice this
  // client cannot get an answer out of is no proof that anybody was told, so the frame stays.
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

  // The bound's client half: a frame whose give-up reached nobody comes back, and the stream may
  // hand it over hundreds of times before its consumer's own cap ends it. Rendering it again,
  // attempting a second notice and raising a second warning to the person on each lap tells
  // nobody anything the first lap did not, so the episode is worked once and the laps after it
  // go back in silence.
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

    // One notice for the episode, and not one per lap, and no line for the laps after it.
    expect(failed).toEqual([{ session: SESSION, eventID: "evt-1" }]);
    expect(logs).toHaveLength(afterTheEpisode);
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
  });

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

// The client is the one place a refusal is known, and its reason with it: the listener sees only
// a `nak`, and gives up on a frame after the client's third failure, so a time it measures alone
// ends near 3 s however long the host stays unable. Each refusal goes to the listener as its class
// (`refused:<class>`) just before its `nak`. Each refusal episode is timed on the host's monotonic
// clock, written to the host's log, and summarized on the reply subjects of the frame that ends
// it, while that frame is still live at the relay.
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
    // The host returns from the frame without a throw: it took it, whenever it writes it.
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
    const placing = Promise.withResolvers<void>();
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
    const placing = Promise.withResolvers<void>();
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

  // A frame the host placed and answers `done` only later (a command that runs, a side question)
  // ended its own episode at its placement. A refusal of a later frame meanwhile opens another
  // episode, which that late `done` must not end.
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

  // The third failure's `done` is the client giving up, not the host taking the frame: the host
  // is still unable, so the episode goes on past it, which is what a listener-only time cannot see.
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
      // Refused before the host returns from it, so the return places nothing.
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
    // Not followed, and already written: each is answered done by the relay itself.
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
    // The host is still at the first of these when the relay closes: the second waits behind it.
    const placing = Promise.withResolvers<void>();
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
    // The host returning from a frame the close answered places nothing.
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
    const { clock, delivery, replies, state, settled } = setup({ monotonic: () => steady.now });
    state.deliver = () => Promise.reject(new Error("the host is busy"));
    delivery.receive(relay({ seq: 1 }));
    await settled();
    // The wall clock steps an hour ahead, as a time correction steps it, while 1.5 s pass.
    clock.now += 3_600_000;
    steady.now += 1_500;
    state.deliver = () => undefined;
    delivery.receive(relay({ seq: 2, reply: "_INBOX.taken" }));

    expect(summaries(replies)).toEqual([["_INBOX.taken", "refusal:taken:1500:0:1:busy"]]);
  });

  test("an episode longer than ten digits of milliseconds reads 9999999999", async () => {
    const steady = { now: 0 };
    const { delivery, replies, state, settled } = setup({ monotonic: () => steady.now });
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
    const { delivery, replies, state, settled } = setup({ monotonic: () => steady.now });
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
    const placing = Promise.withResolvers<void>();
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
  // at the stream. A frame this session cannot take sits unacked below frames it took and acked,
  // so the server's contiguous ack floor stays under it, and a restart at that floor hands back
  // all three: the lost frame and the two acked ones (measured on a real nats-server by the
  // tester: [1 2 3] with AckFloor 0, Delivered 3, NumAckPending 1). What may not happen is a
  // person being shown one of those messages twice, and this is where that is decided: the
  // ledger's record survives the restart through the host's snapshot, so the repeats are
  // answered `done` and handed to nobody, and only the frame nobody could take comes back.
  test("a restart that hands back frames above a stuck one shows the recipient none of them again", async () => {
    const clock = { now: T0 };
    const persisted: { snapshot?: LedgerSnapshot } = {};
    const before = deliveryLedger(clock, persisted);
    const first = setup({ clock, ledger: before });
    // The frame nobody can take: its host fails it on every delivery, and its give-up reaches
    // nobody, so it is answered `nak` and stays unacked on the stream.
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
    // The first frame the host takes after its three failures ends that refusal episode.
    expect(repliesTo(first.replies, "_INBOX.2")).toEqual([
      "received",
      "refusal:taken:0:0:3:busy",
      "done",
    ]);
    expect(repliesTo(first.replies, "_INBOX.3")).toEqual(["received", "done"]);

    // The restart at the ack floor, which stands below the stuck frame: the server hands back
    // every message above that floor, the two acked ones included.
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

    // What the recipient saw: the stuck frame alone, and the two it had already been shown were
    // answered to the server without ever reaching the host.
    expect(seqs(second.handed)).toEqual([1]);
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
      relay({ seq: 1, subject: normal, payload: frame("normal-1", normal, "github.delivery-1") })
    );
    await settled();
    delivery.receive(
      relay({ seq: 2, subject: ci, payload: frame("ci-1", ci, "github-ci.delivery-1") })
    );
    await settled();
    delivery.receive(
      relay({ seq: 3, subject: ci, payload: frame("ci-retry", ci, "github-ci.delivery-1") })
    );
    await settled();
    expect(handed.map((item) => item.subject)).toEqual([normal, ci]);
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
  // The shared table of the kinds a session follows only by naming them, ci and stream, which the
  // listener's subject index runs too (packages/envoy/internal/store/subject_index_test.go): a
  // frame is handed exactly when the listener's index would hand it, so none is dropped in silence
  // after the listener delivered it.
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
      relay({ seq: 1, subject: "notifications.github.acme.widgets.pr.7.checks", reply: "_INBOX.1" })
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

  // The relay's restart at the ack floor deletes the session's consumer and creates it again, and
  // the new consumer counts its deliveries from 1: a frame the host refused comes back with
  // `Envoy-Delivered: 1`. The client still holds it unwritten, so it is late whatever its count
  // says (dispatch://INFRA-9279).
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

  // A stream's sequences can go back while it keeps its identity (the listener's
  // `RestartAtFloor`: "the messages now at the sequences up to it are ones the consumer was never
  // handed"). A new message at a sequence the client still holds for an older, refused one is a
  // first delivery: only a copy of the same stored message is late.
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

    // A nak leaves the frame unwritten: the point stays below it.
    delivery.receive(relay({ seq: 9 }));
    handed[2]?.nak();
    expect(delivery.resumePoint()).toEqual({ stream_id: STREAM, seq: 8 });
  });

  // A refused frame whose next copy is already written (the ledger holds its event) is answered
  // `done` as it arrives. It is no longer held, so the point passes it.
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

  // The listener answers a resume point of another stream `gap: true`: that gap is the
  // replacement, told as `stream_recreated` alone.
  test("an answer naming another stream than the resume point's is told once", () => {
    const { delivery, gaps } = setup();
    delivery.restore({ resume: { stream_id: "stream-old", seq: 90 }, follows: {} });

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
      gap: true,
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

  // A session whose process dies right after a frame told it of a replaced stream comes back
  // from what it persisted. A snapshot still naming the old stream would make the next answer,
  // which names the new one, tell the same replacement a second time.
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

  test("a replacement told by a frame already written is persisted with its answer, and a restart from it tells nothing", () => {
    const { delivery, gaps, handed, replies, persisted, clock } = setup({
      ledger: { delivered: (identity) => identity.event_id === "evt-1" },
    });
    delivery.restore({ resume: { stream_id: "stream-old", seq: 9 }, follows: {} });
    delivery.registration();

    delivery.receive(relay({ seq: 1, streamID: "stream-new", gap: true, reply: "_INBOX.1" }));

    expect(gaps.map((notice) => notice.kind)).toEqual(["retention_gap", "stream_recreated"]);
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

  test("a replacement told by a frame still held is persisted below that frame, and a restart from it tells nothing", () => {
    const { delivery, gaps, handed, persisted, state, clock } = setup();
    // The host is still writing the frame when the process dies.
    state.deliver = () => new Promise<void>(() => undefined);
    delivery.restore({ resume: { stream_id: "stream-old", seq: 9 }, follows: {} });
    delivery.registration();

    delivery.receive(relay({ seq: 3, streamID: "stream-new", reply: "_INBOX.3" }));
    // A redelivery of the held frame and the frame behind it tell nothing, so they persist nothing.
    delivery.receive(relay({ seq: 3, streamID: "stream-new", delivered: 2, reply: "_INBOX.3b" }));
    delivery.receive(relay({ seq: 4, streamID: "stream-new", reply: "_INBOX.4" }));

    expect(gaps.map((notice) => notice.kind)).toEqual(["stream_recreated"]);
    expect(seqs(handed)).toEqual([3]);
    // The persisted point names the new stream and stays below the frame the host still holds.
    expect(persisted).toEqual([{ resume: { stream_id: "stream-new", seq: 2 }, follows: {} }]);

    const restarted = setup({ clock });
    restarted.delivery.restore(savedSnapshot(persisted));
    expect(restarted.delivery.registration().resume).toEqual({ stream_id: "stream-new", seq: 2 });
    restarted.delivery.answered(answerOn("stream-new"));
    restarted.delivery.receive(relay({ seq: 3, streamID: "stream-new", delivered: 2 }));

    expect(restarted.gaps).toEqual([]);
    expect(seqs(restarted.handed)).toEqual([3]);
  });

  // A restore, or a loss that keeps the stream's id, takes the stream's sequences back under the
  // session's resume point, and the listener answers a point past the stream's end `gap: true` at
  // every registration, wherever the consumer starts. The answer lowers the point to the
  // consumer's floor, so the next heartbeat resumes inside the stream and the gap is told once.
  test("a resume point past the stream's end is told once; the next resumes at the floor", () => {
    const { delivery, gaps, persisted } = setup();
    delivery.restore({ resume: { stream_id: STREAM, seq: 90 }, follows: {} });
    const answer = {
      mode: "consumer",
      subject: deliverSubject(SESSION),
      stream_id: STREAM,
      consumer_start: 5,
    } as const;

    expect(delivery.registration().resume).toEqual({ stream_id: STREAM, seq: 90 });
    delivery.answered({ ...answer, gap: true });
    expect(delivery.registration().resume).toEqual({ stream_id: STREAM, seq: 4 });
    delivery.answered({ ...answer, gap: false });

    expect(gaps.map((notice) => notice.kind)).toEqual(["retention_gap"]);
    expect(persisted.at(-1)?.resume).toEqual({ stream_id: STREAM, seq: 4 });
  });

  // A consumer the registration finds keeps its own start, and one that stands past the
  // stream's end too is answered a gap again at the floor it gave: the same loss, told once.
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

  // An answer with no gap ends the loss the lowered floor named. A session that then takes no
  // frame, stays away past the stream's age and loses its consumer is answered a gap again at the
  // same floor: a new loss, told again.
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
    expect(delivery.registration().resume).toEqual({ stream_id: STREAM, seq: 4 });
    delivery.answered({ ...answer, gap: true });

    expect(gaps.map((notice) => notice.kind)).toEqual(["retention_gap", "retention_gap"]);
  });
});

describe("what the registration resumes at", () => {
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
});

// A ledger restored from a bounded record answers a frame that record left out with a promise
// (`DeliveryLedger.delivered`). The frame waits for the answer at the head of the queue and is
// handed to the host at most once, after it.
describe("a frame the ledger answers only after a load", () => {
  const ticks = async () => {
    for (let tick = 0; tick < 8; tick += 1) await Promise.resolve();
  };

  for (const [written, handedAfter, answered] of [
    [false, [1, 2], ["received"]],
    [true, [2], ["received", "done"]],
  ] as const) {
    test(`waits for the answer, and is ${written ? "answered done" : "handed once"} when it says ${written ? "written" : "not written"}`, async () => {
      const answer = Promise.withResolvers<boolean>();
      const { delivery, handed, replies } = setup({
        ledger: { delivered: (frame) => (frame.event_id === "evt-1" ? answer.promise : false) },
      });
      delivery.receive(relay({ seq: 1, reply: "_INBOX.later" }));
      delivery.receive(relay({ seq: 2, reply: "_INBOX.next" }));
      await ticks();
      expect(seqs(handed)).toEqual([]);
      expect(repliesTo(replies, "_INBOX.later")).toEqual(["received"]);

      answer.resolve(written);
      await ticks();
      expect(seqs(handed)).toEqual([...handedAfter]);
      expect(repliesTo(replies, "_INBOX.later")).toEqual([...answered]);
    });
  }

  test("goes back to the stream when the answer cannot be read, and the next frame goes on", async () => {
    const answer = Promise.withResolvers<boolean>();
    const { delivery, handed, replies } = setup({
      ledger: { delivered: (frame) => (frame.event_id === "evt-1" ? answer.promise : false) },
    });
    delivery.receive(relay({ seq: 1, reply: "_INBOX.later" }));
    delivery.receive(relay({ seq: 2, reply: "_INBOX.next" }));
    answer.reject(new Error("the session's entries could not be read"));
    await ticks();

    expect(repliesTo(replies, "_INBOX.later")).toEqual(["received", "nak"]);
    expect(seqs(handed)).toEqual([2]);
  });
});
