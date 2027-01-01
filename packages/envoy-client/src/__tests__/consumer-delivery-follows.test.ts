import { describe, expect, test } from "bun:test";
import {
  type ConsumerDelivery,
  type ConsumerDeliveryHost,
  type ConsumerDeliverySnapshot,
  ConsumerDeliverySnapshotSchema,
  type ConsumerFrame,
  createConsumerDelivery,
} from "../consumer-delivery";
import { FOLLOW_CLOCK_ALLOWANCE_MS } from "../host/follows";
import type { RelayMessage } from "../relay-frame";
import type { DeliveryAnswer } from "../transport";
import { AGENT, SESSION } from "./consumer-session";

const STREAM = "stream-follows";
const MINUTE = 60_000;
const T0 = Date.parse("2026-12-27T00:00:00Z");
const END = T0 + 10 * MINUTE;
const LAST_OWED = END + FOLLOW_CLOCK_ALLOWANCE_MS;
const AFTER_END = LAST_OWED + 1;

const ROLE_TOPIC = "notifications.dispatch.issue.INFRA.INFRA-1.>";
const ROLE_POST = "notifications.dispatch.issue.INFRA.INFRA-1.comment";
const SHARED_TOPIC = "notifications.dispatch.issue.INFRA.INFRA-2.>";
const SHARED_POST = "notifications.dispatch.issue.INFRA.INFRA-2.comment";
const OTHER_TOPIC = "notifications.dispatch.issue.INFRA.INFRA-3.>";
const OTHER_POST = "notifications.dispatch.issue.INFRA.INFRA-3.comment";

function relay(
  seq: number,
  subject: string,
  storedAt: number,
  delivered = 1,
  streamID = STREAM
): RelayMessage {
  const headers: Record<string, string> = {
    "Envoy-Subject": subject,
    "Envoy-Stream-Seq": String(seq),
    "Envoy-Stream-Id": streamID,
    "Envoy-Delivered": String(delivered),
    "Envoy-Stored-At": new Date(storedAt).toISOString(),
  };
  return {
    data: JSON.stringify({ source: "agent", event_id: `evt-${seq}` }),
    reply: `_INBOX.follows.${seq}.${delivered}`,
    headers: { get: (name) => headers[name] ?? "" },
  };
}

function setup(now = T0, isForSubagent?: ConsumerDeliveryHost["isForSubagent"]) {
  const clock = { now };
  const handed: ConsumerFrame[] = [];
  const answers: Array<readonly [string, "done" | "nak"]> = [];
  const saves: ConsumerDeliverySnapshot[] = [];
  const delivery = createConsumerDelivery({
    sessionID: SESSION,
    host: {
      deliver: (frame) => {
        handed.push(frame);
      },
      gap: () => undefined,
      log: () => undefined,
      ...(isForSubagent === undefined ? {} : { isForSubagent }),
    },
    ledger: { delivered: () => false, liveFailed: async () => false },
    publish: (reply, body) => {
      if (body === "done" || body === "nak") answers.push([reply, body]);
    },
    persist: (snapshot) => {
      saves.push(snapshot);
      return true;
    },
    now: () => clock.now,
    monotonic: () => clock.now,
    every: () => () => undefined,
  });
  return {
    clock,
    delivery,
    handed,
    saves,
    answersTo: (seq: number, delivered = 1) =>
      answers
        .filter(([reply]) => reply === `_INBOX.follows.${seq}.${delivered}`)
        .map(([, body]) => body),
  };
}

function answer(fields: Partial<DeliveryAnswer>): DeliveryAnswer {
  return {
    mode: "consumer",
    subject: `notifications.envoy.deliver.${SESSION}`,
    stream_id: STREAM,
    gap: false,
    ...fields,
  };
}

const seqs = (frames: readonly ConsumerFrame[]) => frames.map((frame) => frame.streamSeq);

const owedSeqs = (delivery: ConsumerDelivery) =>
  delivery.snapshot().drain?.owed.map(({ seq }) => seq);

function reread(snapshot: ConsumerDeliverySnapshot | undefined): ConsumerDeliverySnapshot {
  return ConsumerDeliverySnapshotSchema.parse(JSON.parse(JSON.stringify(snapshot)));
}

describe("adopted follows", () => {
  test("a listener-only topic with an unknown follow time delivers its older backlog", () => {
    const { delivery, handed } = setup(END);
    delivery.adoptFollows([ROLE_TOPIC]);
    delivery.setFollowed([ROLE_TOPIC]);
    delivery.receive(relay(1, ROLE_POST, T0));

    expect(seqs(handed)).toEqual([1]);
  });

  test("adopting a topic keeps the time the session already follows it from", () => {
    const { delivery, handed, answersTo } = setup();
    delivery.setFollowed([ROLE_TOPIC]);
    delivery.adoptFollows([ROLE_TOPIC, OTHER_TOPIC]);
    delivery.receive(relay(1, ROLE_POST, T0 - MINUTE));
    delivery.receive(relay(2, ROLE_POST, T0));
    delivery.receive(relay(3, OTHER_POST, T0 - MINUTE));

    expect(answersTo(1)).toEqual(["done"]);
    expect(seqs(handed)).toEqual([2, 3]);
  });

  test("a topic adopted from a known time delivers what was stored since then, and nothing older", () => {
    const { delivery, handed, answersTo } = setup(END);
    delivery.adoptFollows([ROLE_TOPIC], T0);
    delivery.setFollowed([ROLE_TOPIC]);
    delivery.receive(relay(1, ROLE_POST, T0 - MINUTE));
    delivery.receive(relay(2, ROLE_POST, T0));

    expect(answersTo(1)).toEqual(["done"]);
    expect(seqs(handed)).toEqual([2]);
  });

  test.each([
    ["an earlier", T0 + 2 * MINUTE, T0],
    ["a later", T0, T0 + 2 * MINUTE],
  ])("a follow that gets %s time counts from the earlier of the two", (_what, own, other) => {
    const { delivery, handed, answersTo } = setup(END);
    delivery.adoptFollows([ROLE_TOPIC], own);
    delivery.setFollowed([ROLE_TOPIC]);
    delivery.dateFollow(ROLE_TOPIC, other);
    delivery.receive(relay(1, ROLE_POST, T0 - MINUTE));
    delivery.receive(relay(2, ROLE_POST, T0 + MINUTE));

    expect(answersTo(1)).toEqual(["done"]);
    expect(seqs(handed)).toEqual([2]);
  });

  test("an adopted topic's backlog is still owed after a restart", () => {
    const original = setup(END);
    original.delivery.adoptFollows([ROLE_TOPIC]);

    const restarted = setup(END + MINUTE);
    restarted.delivery.restore(reread(original.delivery.snapshot()));
    restarted.delivery.setFollowed([ROLE_TOPIC]);
    restarted.delivery.receive(relay(1, ROLE_POST, T0));

    expect(seqs(restarted.handed)).toEqual([1]);
  });
});

describe("ended follows", () => {
  test("a new time for a follow leaves a message that was put off, and the end of its topic, as they are", () => {
    const { delivery, handed } = setup(END);
    delivery.adoptFollows([ROLE_TOPIC], T0 + MINUTE);
    delivery.receive(relay(5, ROLE_POST, END - MINUTE));
    handed.at(-1)?.nak("busy");
    delivery.endFollowsAt([ROLE_TOPIC], END);
    delivery.dateFollow(ROLE_TOPIC, T0);
    const { resume, follows, ended } = delivery.snapshot();
    expect({ resume, follows, ended }).toEqual({
      resume: { stream_id: STREAM, seq: 4 },
      follows: { [ROLE_TOPIC]: T0 },
      ended: { [ROLE_TOPIC]: END },
    });
  });

  test("an ended role follow brings its older frames, also where the next registration leaves it out", () => {
    const { delivery, handed, clock, answersTo } = setup();
    delivery.setFollowed([ROLE_TOPIC, OTHER_TOPIC]);
    delivery.receive(relay(5, ROLE_POST, END - MINUTE));
    handed.at(-1)?.nak("busy");
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    delivery.receive(relay(9, OTHER_POST, AFTER_END));
    handed.at(-1)?.done();
    expect(owedSeqs(delivery)).toEqual([5]);
    expect(delivery.registration().resume).toEqual({ stream_id: STREAM, seq: 4 });

    delivery.setFollowed([OTHER_TOPIC]);
    delivery.receive(relay(5, ROLE_POST, END - MINUTE, 2));
    expect(seqs(handed)).toEqual([5, 9, 5]);
    handed.at(-1)?.done();
    expect(answersTo(5, 2)).toEqual(["done"]);
    expect(owedSeqs(delivery)).toEqual([]);
    expect(delivery.registration().resume).toEqual({ stream_id: STREAM, seq: 9 });
    expect(Object.keys(delivery.snapshot().follows)).toEqual([OTHER_TOPIC, ROLE_TOPIC]);
  });

  test("a quiet topic brings what it is owed and no later post, whatever other mail came since its end", () => {
    const { delivery, handed, clock, answersTo } = setup();
    delivery.setFollowed([ROLE_TOPIC]);
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    clock.now = END + 24 * 60 * MINUTE;
    delivery.receive(relay(2, AGENT, LAST_OWED));
    handed.at(-1)?.done();
    delivery.receive(relay(3, AGENT, AFTER_END));
    handed.at(-1)?.done();
    delivery.receive(relay(4, ROLE_POST, AFTER_END));
    delivery.receive(relay(1, ROLE_POST, END - MINUTE, 2));

    expect(answersTo(4)).toEqual(["done"]);
    expect(seqs(handed)).toEqual([2, 3, 1]);
  });

  test("every older frame stays owed until it completes, in whatever order the retries return", () => {
    const { delivery, handed, clock } = setup();
    delivery.setFollowed([ROLE_TOPIC]);
    delivery.receive(relay(5, ROLE_POST, END - 2 * MINUTE));
    handed.at(-1)?.nak("busy");
    delivery.receive(relay(6, ROLE_POST, END - MINUTE));
    handed.at(-1)?.nak("busy");
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    delivery.receive(relay(9, AGENT, AFTER_END));
    handed.at(-1)?.done();

    delivery.receive(relay(6, ROLE_POST, END - MINUTE, 2));
    handed.at(-1)?.done();
    expect(owedSeqs(delivery)).toEqual([5]);
    delivery.receive(relay(5, ROLE_POST, END - 2 * MINUTE, 2));
    handed.at(-1)?.done();
    expect(owedSeqs(delivery)).toEqual([]);
    expect(delivery.registration().resume).toEqual({ stream_id: STREAM, seq: 9 });
  });

  test("a refused frame of another topic is not owed to an ended topic", () => {
    const { delivery, handed, clock } = setup();
    delivery.setFollowed([ROLE_TOPIC, OTHER_TOPIC]);
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    delivery.receive(relay(8, OTHER_POST, END - MINUTE));
    handed.at(-1)?.nak("busy");
    delivery.receive(relay(9, AGENT, AFTER_END));

    expect(owedSeqs(delivery)).toEqual([]);
    expect(delivery.registration().resume).toEqual({ stream_id: STREAM, seq: 7 });
  });

  test("a post stored after the end is dropped, and one stored before it still arrives", () => {
    const { delivery, handed, clock, answersTo } = setup();
    delivery.setFollowed([ROLE_TOPIC]);
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    delivery.receive(relay(7, ROLE_POST, AFTER_END));
    delivery.receive(relay(5, ROLE_POST, END - MINUTE));
    delivery.receive(relay(6, ROLE_POST, LAST_OWED));

    expect(answersTo(7)).toEqual(["done"]);
    expect(seqs(handed)).toEqual([5, 6]);
    handed[0]?.done();
    expect(owedSeqs(delivery)).toEqual([6]);
    handed[1]?.done();
    expect(owedSeqs(delivery)).toEqual([]);
  });

  test("a post stored after the end still arrives through another follow of its subject", () => {
    const { delivery, handed, clock, answersTo } = setup();
    delivery.setFollowed([ROLE_TOPIC, ROLE_POST]);
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    delivery.receive(relay(1, ROLE_POST, AFTER_END));
    delivery.receive(relay(2, ROLE_POST.replace("comment", "status"), AFTER_END));

    expect(seqs(handed)).toEqual([1]);
    expect(answersTo(2)).toEqual(["done"]);
  });

  test("a post stored after the end still arrives where a subagent follows it", () => {
    const { delivery, handed, clock, answersTo } = setup(
      T0,
      ({ subject }) => subject === ROLE_POST
    );
    delivery.setFollowed([ROLE_TOPIC]);
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    delivery.receive(relay(1, ROLE_POST, AFTER_END));
    delivery.receive(relay(2, ROLE_POST.replace("comment", "status"), AFTER_END));

    expect(seqs(handed)).toEqual([1]);
    expect(answersTo(2)).toEqual(["done"]);
    expect(delivery.snapshot().ended).toEqual({ [ROLE_TOPIC]: END });
  });

  test("a refresh of the registered topics keeps the end", () => {
    const { delivery, handed, clock, answersTo } = setup();
    delivery.setFollowed([ROLE_TOPIC, OTHER_TOPIC]);
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    delivery.setFollowed([ROLE_TOPIC, OTHER_TOPIC]);
    delivery.adoptFollows([ROLE_TOPIC]);
    delivery.receive(relay(1, ROLE_POST, AFTER_END));

    expect(seqs(handed)).toEqual([]);
    expect(answersTo(1)).toEqual(["done"]);
    expect(delivery.snapshot().ended).toEqual({ [ROLE_TOPIC]: END });
  });

  test("a refresh that leaves out an ended topic does not lose its owed retry", () => {
    const { delivery, handed, clock } = setup();
    delivery.setFollowed([ROLE_TOPIC, OTHER_TOPIC]);
    delivery.receive(relay(5, ROLE_POST, END - MINUTE));
    handed.at(-1)?.nak("busy");
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    delivery.setFollowed([OTHER_TOPIC]);
    delivery.receive(relay(5, ROLE_POST, END - MINUTE, 2));

    expect(seqs(handed)).toEqual([5, 5]);
  });

  test("following one ended topic again leaves the other topic ended", () => {
    const { delivery, handed, clock, answersTo } = setup();
    delivery.setFollowed([ROLE_TOPIC, SHARED_TOPIC]);
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC, SHARED_TOPIC], END);
    delivery.resumeFollows([SHARED_TOPIC]);
    delivery.receive(relay(1, SHARED_POST, AFTER_END));
    delivery.receive(relay(2, ROLE_POST, AFTER_END));

    expect(seqs(handed)).toEqual([1]);
    expect(answersTo(2)).toEqual(["done"]);
    expect(delivery.snapshot().ended).toEqual({ [ROLE_TOPIC]: END });
  });

  test("a topic followed again stays followed from its first time after a restart", () => {
    const original = setup();
    original.delivery.setFollowed([ROLE_TOPIC]);
    original.clock.now = END;
    original.delivery.endFollowsAt([ROLE_TOPIC], END);
    original.delivery.receive(relay(1, ROLE_POST, AFTER_END));
    expect(original.answersTo(1)).toEqual(["done"]);
    original.delivery.resumeFollows([ROLE_TOPIC]);

    const restarted = setup(END + MINUTE);
    restarted.delivery.restore(reread(original.delivery.snapshot()));
    restarted.delivery.setFollowed([ROLE_TOPIC]);
    restarted.delivery.receive(relay(2, ROLE_POST, AFTER_END));
    restarted.delivery.receive(relay(3, ROLE_POST, END - MINUTE));

    expect(seqs(restarted.handed)).toEqual([2, 3]);
    expect(restarted.delivery.snapshot().ended).toBeUndefined();
  });
});

describe("an ended topic stays registered", () => {
  test("a post stored before the end that the session never got still shows after later mail came first", () => {
    const { delivery, handed, clock } = setup();
    delivery.setFollowed([ROLE_TOPIC, OTHER_TOPIC]);
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    delivery.receive(relay(9, OTHER_POST, AFTER_END));
    handed.at(-1)?.done();
    delivery.setFollowed([OTHER_TOPIC]);

    delivery.receive(relay(5, ROLE_POST, END - MINUTE, 2));
    expect(seqs(handed)).toEqual([9, 5]);
  });

  test("a session that gets no other mail answers a post stored after the end without showing it", () => {
    const { delivery, handed, clock, answersTo } = setup();
    delivery.setFollowed([ROLE_TOPIC]);
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    clock.now = END + 24 * 60 * MINUTE;
    delivery.receive(relay(5, ROLE_POST, clock.now));
    delivery.setFollowed([]);

    expect(seqs(handed)).toEqual([]);
    expect(answersTo(5)).toEqual(["done"]);
    expect(delivery.snapshot().ended).toEqual({ [ROLE_TOPIC]: END });
    expect(Object.keys(delivery.snapshot().follows)).toEqual([ROLE_TOPIC]);
  });

  test("a restart while posts are owed shows them, and none that was stored after the end", () => {
    const original = setup();
    original.delivery.setFollowed([ROLE_TOPIC, OTHER_TOPIC]);
    original.clock.now = END;
    original.delivery.endFollowsAt([ROLE_TOPIC], END);
    original.delivery.receive(relay(9, OTHER_POST, AFTER_END));
    original.handed.at(-1)?.done();

    const restarted = setup(END + MINUTE);
    restarted.delivery.restore(reread(original.delivery.snapshot()));
    restarted.delivery.setFollowed([OTHER_TOPIC]);
    restarted.delivery.receive(relay(5, ROLE_POST, END - MINUTE, 2));
    restarted.delivery.receive(relay(10, ROLE_POST, AFTER_END));

    expect(seqs(restarted.handed)).toEqual([5]);
    expect(restarted.answersTo(10)).toEqual(["done"]);
    expect(restarted.delivery.snapshot().ended).toEqual({ [ROLE_TOPIC]: END });
  });
});

describe("a drain across a restart", () => {
  for (const later of ["before", "after"] as const) {
    test(`a retry survives restart with the later frame received ${later} restart`, () => {
      const original = setup();
      original.delivery.setFollowed([ROLE_TOPIC, OTHER_TOPIC]);
      original.delivery.receive(relay(5, ROLE_POST, END - MINUTE));
      original.handed.at(-1)?.nak("busy");
      original.clock.now = END;
      original.delivery.endFollowsAt([ROLE_TOPIC], END);
      const restarted = setup(END + MINUTE);
      const passing = later === "before" ? original : restarted;
      if (later === "after") restarted.delivery.restore(reread(original.delivery.snapshot()));
      passing.delivery.receive(relay(9, OTHER_POST, AFTER_END));
      passing.handed.at(-1)?.done();
      if (later === "before") restarted.delivery.restore(reread(original.delivery.snapshot()));
      restarted.delivery.setFollowed([ROLE_TOPIC, OTHER_TOPIC]);

      expect(owedSeqs(restarted.delivery)).toEqual([5]);
      expect(restarted.delivery.registration().resume).toEqual({ stream_id: STREAM, seq: 4 });
      restarted.delivery.receive(relay(5, ROLE_POST, END - MINUTE, 2));
      expect(seqs(restarted.handed).at(-1)).toBe(5);
      restarted.handed.at(-1)?.done();
      expect(owedSeqs(restarted.delivery)).toEqual([]);
    });
  }

  test("an owed frame that arrives after the end is saved before the host finishes it", () => {
    const original = setup();
    original.delivery.setFollowed([ROLE_TOPIC]);
    original.clock.now = END;
    original.delivery.endFollowsAt([ROLE_TOPIC], END);
    original.delivery.receive(relay(5, ROLE_POST, END - MINUTE));

    const restarted = setup(END + MINUTE);
    restarted.delivery.restore(reread(original.saves.at(-1)));
    restarted.delivery.receive(relay(9, AGENT, AFTER_END));
    expect(owedSeqs(restarted.delivery)).toEqual([5]);
    restarted.delivery.receive(relay(5, ROLE_POST, END - MINUTE, 2));
    restarted.handed.at(-1)?.done();
    expect(owedSeqs(restarted.delivery)).toEqual([]);
  });

  test("an owed frame whose saved time cannot be read stays owed until it comes again", () => {
    const snapshot: ConsumerDeliverySnapshot = {
      resume: { stream_id: STREAM, seq: 4 },
      follows: { [ROLE_TOPIC]: T0 },
      ended: { [ROLE_TOPIC]: END },
      drain: { owed: [{ seq: 5, subject: ROLE_POST, stored_at: "not a time" }] },
    };
    const { delivery, handed } = setup(END + MINUTE);
    delivery.setFollowed([OTHER_TOPIC]);

    expect(ConsumerDeliverySnapshotSchema.safeParse(snapshot).success).toBe(false);
    delivery.restore(snapshot);
    expect(Object.keys(delivery.snapshot().follows)).toEqual([ROLE_TOPIC, OTHER_TOPIC]);
    expect(owedSeqs(delivery)).toEqual([5]);
    expect(delivery.registration().resume).toEqual({ stream_id: STREAM, seq: 4 });

    delivery.receive(relay(5, ROLE_POST, END - MINUTE, 2));
    expect(seqs(handed)).toEqual([5]);
    handed.at(-1)?.done();
    expect(owedSeqs(delivery)).toEqual([]);
  });
});

describe("what the listener's answer settles in a drain", () => {
  test("the listener's start clears only refused debts below that start", () => {
    const { delivery, handed, clock } = setup();
    delivery.setFollowed([ROLE_TOPIC]);
    delivery.receive(relay(5, ROLE_POST, END - MINUTE));
    handed.at(-1)?.nak("busy");
    delivery.receive(relay(6, ROLE_POST, END - MINUTE));
    handed.at(-1)?.nak("busy");
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    delivery.receive(relay(9, AGENT, AFTER_END));
    handed.at(-1)?.done();

    delivery.answered(answer({ consumer_start: 6 }));
    expect(delivery.registration().resume).toEqual({ stream_id: STREAM, seq: 5 });
    expect(owedSeqs(delivery)).toEqual([6]);
    delivery.answered(answer({ consumer_start: 7 }));
    expect(owedSeqs(delivery)).toEqual([]);
    expect(delivery.registration().resume).toEqual({ stream_id: STREAM, seq: 9 });
  });

  test("a start past a frame still in the host does not finish that frame", () => {
    const { delivery, handed, clock } = setup();
    delivery.setFollowed([ROLE_TOPIC]);
    delivery.receive(relay(5, ROLE_POST, END - MINUTE));
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    delivery.receive(relay(9, AGENT, AFTER_END));
    handed.at(-1)?.done();
    delivery.answered(answer({ consumer_start: 10 }));

    expect(owedSeqs(delivery)).toEqual([5]);
    expect(delivery.registration().resume).toEqual({ stream_id: STREAM, seq: 4 });
    handed[0]?.done();
    expect(owedSeqs(delivery)).toEqual([]);
  });

  test("a gap that names a refused frame does not settle it", () => {
    const { delivery, handed, clock } = setup();
    delivery.setFollowed([ROLE_TOPIC]);
    delivery.receive(relay(5, ROLE_POST, END - MINUTE));
    handed.at(-1)?.nak("busy");
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    delivery.receive(relay(9, AGENT, AFTER_END));
    handed.at(-1)?.done();
    delivery.answered(answer({ gap: true, gap_key: { stream_id: STREAM, sequence: 5 } }));

    expect(owedSeqs(delivery)).toEqual([5]);
    expect(delivery.registration().resume).toEqual({ stream_id: STREAM, seq: 4 });
  });

  test("a recreated stream discards the old debts and keeps the end", () => {
    const { delivery, handed, clock, answersTo } = setup();
    delivery.setFollowed([ROLE_TOPIC]);
    delivery.receive(relay(5, ROLE_POST, END - MINUTE));
    handed.at(-1)?.nak("busy");
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    delivery.receive(relay(9, AGENT, AFTER_END));
    handed.at(-1)?.done();
    delivery.answered(answer({ stream_id: "stream-new", gap: true, consumer_start: 1 }));

    expect(owedSeqs(delivery)).toEqual([]);
    delivery.receive(relay(1, ROLE_POST, AFTER_END, 1, "stream-new"));
    delivery.receive(relay(2, ROLE_POST, LAST_OWED, 1, "stream-new"));
    expect(answersTo(1)).toEqual(["done"]);
    expect(seqs(handed)).toEqual([5, 9, 2]);
  });
});

describe("a refused frame of a topic that is left", () => {
  const LEAVES = [
    ["an unfollow", (delivery: ConsumerDelivery) => delivery.unfollow([SHARED_TOPIC])],
    [
      "a registration without it",
      (delivery: ConsumerDelivery) => delivery.setFollowed([OTHER_TOPIC]),
    ],
  ] as const;

  for (const [how, leave] of LEAVES) {
    test(`moves the saved point past it, refused before or after ${how}`, () => {
      const { delivery, handed, saves } = setup();
      delivery.setFollowed([SHARED_TOPIC, OTHER_TOPIC]);
      delivery.receive(relay(10, SHARED_POST, T0));
      delivery.receive(relay(11, SHARED_POST, T0));
      const [first, second] = handed;
      first?.nak();
      delivery.receive(relay(12, AGENT, T0));
      handed.at(-1)?.done();
      delivery.persist();
      expect(saves.at(-1)?.resume?.seq).toBe(9);

      leave(delivery);
      expect(saves.at(-1)?.resume?.seq).toBe(10);
      second?.nak();
      expect(saves.at(-1)?.resume?.seq).toBe(12);
    });
  }

  test("still holds the saved point where another follow, a subagent or the session's own address wants it", () => {
    let atSubagent: string | undefined = SHARED_POST;
    const { delivery, handed, saves } = setup(T0, ({ subject }) => subject === atSubagent);
    delivery.setFollowed([ROLE_TOPIC, SHARED_TOPIC, OTHER_TOPIC]);
    for (const [seq, subject] of [
      [5, OTHER_POST],
      [6, SHARED_POST],
      [7, AGENT],
      [8, ROLE_POST],
    ] as const) {
      delivery.receive(relay(seq, subject, T0));
      handed.at(-1)?.nak();
    }
    const point = () => saves.at(-1)?.resume?.seq;
    delivery.unfollow([ROLE_TOPIC, SHARED_TOPIC]);
    expect(point()).toBe(4);
    delivery.unfollow([OTHER_TOPIC]);
    expect(point()).toBe(5);
    atSubagent = undefined;
    delivery.setFollowed([]);
    expect(point()).toBe(6);

    delivery.receive(relay(7, AGENT, T0, 2));
    handed.at(-1)?.done();
    delivery.persist();
    expect(point()).toBe(8);
  });
});
