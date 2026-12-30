import { describe, expect, test } from "bun:test";
import {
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

function setup(now = T0) {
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
  test("an ended role follow drains its older frames before narrowing", () => {
    const { delivery, handed, clock, answersTo } = setup();
    delivery.setFollowed([ROLE_TOPIC, OTHER_TOPIC]);
    delivery.receive(relay(5, ROLE_POST, END - MINUTE));
    handed.at(-1)?.nak("busy");
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    delivery.receive(relay(9, OTHER_POST, AFTER_END));
    handed.at(-1)?.done();
    expect(delivery.endedFollowsDrained()).toEqual([]);

    delivery.receive(relay(5, ROLE_POST, END - MINUTE, 2));
    expect(seqs(handed)).toEqual([5, 9, 5]);
    expect(delivery.endedFollowsDrained()).toEqual([]);
    handed.at(-1)?.done();
    expect(answersTo(5, 2)).toEqual(["done"]);
    expect(delivery.endedFollowsDrained()).toEqual([ROLE_TOPIC]);

    delivery.setFollowed([OTHER_TOPIC]);
    expect(delivery.endedFollowsDrained()).toEqual([]);
    expect(Object.keys(delivery.snapshot().follows)).toEqual([OTHER_TOPIC]);
  });

  test("a quiet topic waits for a frame beyond the end and clock allowance", () => {
    const { delivery, handed, clock } = setup();
    delivery.setFollowed([ROLE_TOPIC]);
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    delivery.receive(relay(1, ROLE_POST, END - MINUTE));
    handed.at(-1)?.done();
    clock.now = END + 24 * 60 * MINUTE;
    expect(delivery.endedFollowsDrained()).toEqual([]);

    delivery.receive(relay(2, AGENT, LAST_OWED));
    handed.at(-1)?.done();
    expect(delivery.endedFollowsDrained()).toEqual([]);

    delivery.receive(relay(3, AGENT, AFTER_END));
    expect(delivery.endedFollowsDrained()).toEqual([ROLE_TOPIC]);
  });

  test("every older frame must complete, in whatever order the retries return", () => {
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
    expect(delivery.endedFollowsDrained()).toEqual([]);
    delivery.receive(relay(5, ROLE_POST, END - 2 * MINUTE, 2));
    handed.at(-1)?.done();
    expect(delivery.endedFollowsDrained()).toEqual([ROLE_TOPIC]);
  });

  test("a refused frame of another topic does not hold an ended topic", () => {
    const { delivery, handed, clock } = setup();
    delivery.setFollowed([ROLE_TOPIC, OTHER_TOPIC]);
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    delivery.receive(relay(8, OTHER_POST, END - MINUTE));
    handed.at(-1)?.nak("busy");
    delivery.receive(relay(9, AGENT, AFTER_END));

    expect(delivery.endedFollowsDrained()).toEqual([ROLE_TOPIC]);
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
    expect(delivery.endedFollowsDrained()).toEqual([]);
    handed[1]?.done();
    expect(delivery.endedFollowsDrained()).toEqual([ROLE_TOPIC]);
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
    expect(delivery.endedFollowsDrained()).toEqual([ROLE_TOPIC]);
  });

  test("a refresh that leaves out an undrained topic does not lose its owed retry", () => {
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

  test("following one ended topic again leaves the other ended topic draining", () => {
    const { delivery, handed, clock, answersTo } = setup();
    delivery.setFollowed([ROLE_TOPIC, SHARED_TOPIC]);
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC, SHARED_TOPIC], END);
    delivery.resumeFollows([SHARED_TOPIC]);
    delivery.receive(relay(1, SHARED_POST, AFTER_END));
    delivery.receive(relay(2, ROLE_POST, AFTER_END));

    expect(seqs(handed)).toEqual([1]);
    expect(answersTo(2)).toEqual(["done"]);
    expect(delivery.endedFollowsDrained()).toEqual([ROLE_TOPIC]);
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
    expect(restarted.delivery.endedFollowsDrained()).toEqual([]);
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

      expect(restarted.delivery.endedFollowsDrained()).toEqual([]);
      expect(restarted.delivery.registration().resume).toEqual({ stream_id: STREAM, seq: 4 });
      restarted.delivery.receive(relay(5, ROLE_POST, END - MINUTE, 2));
      expect(restarted.delivery.endedFollowsDrained()).toEqual([]);
      restarted.handed.at(-1)?.done();
      expect(restarted.delivery.endedFollowsDrained()).toEqual([ROLE_TOPIC]);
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
    expect(restarted.delivery.endedFollowsDrained()).toEqual([]);
    restarted.delivery.receive(relay(5, ROLE_POST, END - MINUTE, 2));
    restarted.handed.at(-1)?.done();
    expect(restarted.delivery.endedFollowsDrained()).toEqual([ROLE_TOPIC]);
  });

  test("a bad stored time is refused and leaves the session's follows as they were", () => {
    const snapshot: ConsumerDeliverySnapshot = {
      resume: { stream_id: STREAM, seq: 4 },
      follows: { [ROLE_TOPIC]: T0 },
      ended: { [ROLE_TOPIC]: END },
      drain: { owed: [{ seq: 5, subject: ROLE_POST, stored_at: "not a time" }] },
    };
    const { delivery } = setup();
    delivery.setFollowed([OTHER_TOPIC]);

    expect(ConsumerDeliverySnapshotSchema.safeParse(snapshot).success).toBe(false);
    expect(() => delivery.restore(snapshot)).toThrow("not a time");
    expect(delivery.snapshot()).toEqual({ follows: { [OTHER_TOPIC]: T0 } });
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
    expect(delivery.endedFollowsDrained()).toEqual([]);
    delivery.answered(answer({ consumer_start: 7 }));
    expect(delivery.endedFollowsDrained()).toEqual([ROLE_TOPIC]);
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

    expect(delivery.endedFollowsDrained()).toEqual([]);
    expect(delivery.registration().resume).toEqual({ stream_id: STREAM, seq: 4 });
    handed[0]?.done();
    expect(delivery.endedFollowsDrained()).toEqual([ROLE_TOPIC]);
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

    expect(delivery.endedFollowsDrained()).toEqual([]);
    expect(delivery.registration().resume).toEqual({ stream_id: STREAM, seq: 4 });
  });

  test("stream recreation discards old debts but requires new-stream time evidence", () => {
    const { delivery, handed, clock } = setup();
    delivery.setFollowed([ROLE_TOPIC]);
    delivery.receive(relay(5, ROLE_POST, END - MINUTE));
    handed.at(-1)?.nak("busy");
    clock.now = END;
    delivery.endFollowsAt([ROLE_TOPIC], END);
    delivery.receive(relay(9, AGENT, AFTER_END));
    handed.at(-1)?.done();
    delivery.answered(answer({ stream_id: "stream-new", gap: true, consumer_start: 1 }));

    expect(delivery.endedFollowsDrained()).toEqual([]);
    delivery.receive(relay(1, AGENT, LAST_OWED, 1, "stream-new"));
    handed.at(-1)?.done();
    expect(delivery.endedFollowsDrained()).toEqual([]);
    delivery.receive(relay(2, AGENT, AFTER_END, 1, "stream-new"));
    expect(delivery.endedFollowsDrained()).toEqual([ROLE_TOPIC]);
  });
});

describe("a topic followed again while its removal waits", () => {
  const FOLLOWED_AGAIN = T0 + 5 * MINUTE;
  const STALE = T0 + MINUTE;
  const ROLE_LEGACY = "notifications.dispatch.issue.INFRA-1.>";

  test("a control stored before the newer follow does not count, while mail keeps the older interval", () => {
    const { delivery, handed, clock } = setup();
    delivery.setFollowed([ROLE_TOPIC]);
    clock.now = FOLLOWED_AGAIN;
    delivery.followAgain([ROLE_TOPIC]);
    delivery.receive(relay(1, ROLE_POST, STALE));

    expect(delivery.followedBefore(ROLE_TOPIC, STALE)).toBe(false);
    expect(delivery.followedBefore(ROLE_TOPIC, FOLLOWED_AGAIN)).toBe(true);
    expect(seqs(handed)).toEqual([1]);
  });

  test("the newer follow's time is in the save that follows it and still holds after a restart", () => {
    const original = setup();
    original.delivery.setFollowed([ROLE_TOPIC]);
    original.clock.now = FOLLOWED_AGAIN;
    original.delivery.followAgain([ROLE_TOPIC]);

    const restarted = setup(FOLLOWED_AGAIN + MINUTE);
    restarted.delivery.restore(reread(original.saves.at(-1)));
    restarted.delivery.setFollowed([ROLE_TOPIC]);
    restarted.delivery.receive(relay(1, ROLE_POST, STALE));

    expect(restarted.delivery.followedBefore(ROLE_TOPIC, STALE)).toBe(false);
    expect(seqs(restarted.handed)).toEqual([1]);
  });

  test("an accepted removal moves the topic to its newer follow and adds no topic that is not followed", () => {
    const { delivery, handed, clock, answersTo } = setup();
    delivery.setFollowed([ROLE_TOPIC]);
    clock.now = FOLLOWED_AGAIN;
    delivery.followAgain([ROLE_TOPIC]);
    delivery.retainFollows([
      [ROLE_TOPIC, FOLLOWED_AGAIN],
      [OTHER_TOPIC, T0],
    ]);
    delivery.receive(relay(1, ROLE_POST, STALE));
    delivery.receive(relay(2, ROLE_POST, FOLLOWED_AGAIN));
    delivery.receive(relay(3, OTHER_POST, FOLLOWED_AGAIN));

    expect(answersTo(1)).toEqual(["done"]);
    expect(answersTo(3)).toEqual(["done"]);
    expect(seqs(handed)).toEqual([2]);
    expect(Object.keys(delivery.snapshot().follows)).toEqual([ROLE_TOPIC]);
  });

  test("a refused removal leaves its older interval to the twin that holds the interest, whose controls still count only from its own follow", () => {
    const { delivery, handed, clock } = setup();
    delivery.setFollowed([ROLE_TOPIC]);
    clock.now = FOLLOWED_AGAIN;
    delivery.setFollowed([ROLE_TOPIC, ROLE_LEGACY]);
    delivery.setFollowed([ROLE_LEGACY]);
    delivery.retainFollows([[ROLE_LEGACY, T0]]);
    delivery.receive(relay(1, ROLE_POST, STALE));

    expect(seqs(handed)).toEqual([1]);
    expect(delivery.followedBefore(ROLE_LEGACY, STALE)).toBe(false);
    expect(delivery.followedBefore(ROLE_LEGACY, FOLLOWED_AGAIN)).toBe(true);
  });

  for (const drop of ["unfollow", "a refresh without it"] as const) {
    test(`a topic dropped through ${drop} and adopted again counts controls from its adopted time`, () => {
      const { delivery, clock } = setup();
      delivery.setFollowed([ROLE_TOPIC, OTHER_TOPIC]);
      clock.now = FOLLOWED_AGAIN;
      delivery.followAgain([ROLE_TOPIC]);
      if (drop === "unfollow") delivery.unfollow([ROLE_TOPIC]);
      else delivery.setFollowed([OTHER_TOPIC]);
      delivery.adoptFollows([ROLE_TOPIC]);

      expect(delivery.followedBefore(ROLE_TOPIC, STALE)).toBe(true);
    });
  }
});
