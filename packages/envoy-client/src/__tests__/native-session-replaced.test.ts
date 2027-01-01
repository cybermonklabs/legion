import { describe, expect, test } from "bun:test";
import {
  A,
  after,
  afterOf,
  B,
  handles,
  handlesAll,
  items,
  mailOf,
  names,
  pageOf,
  placesOf,
  shown,
  some,
} from "../../test/native/replaced-bench";
import {
  ack,
  answerTo,
  beat,
  comes,
  list,
  session as OWN,
  page,
  type Rig,
  reconnect,
  STORED,
  saveAll,
  saves,
  withOptions,
} from "../../test/native/session-bench";
import { contended, other, own, signedIn, signIns } from "../../test/native/session-rights-bench";
import { heartbeatFence } from "../native/session";

const ids = (of: string, from: number, to: number) =>
  some(of, from, to).map(({ message_id }) => message_id);
const TAKEN = { [A]: { status: "taken" } } as const;

const listAt = (list_seq: bigint) => ({ ...list, list_seq });
const told = (rig: Rig) => saves(rig).flatMap(({ news: { replaced = [] } }) => replaced);
const listOf = (rig: Rig) => {
  const { request } = rig.last("list");
  if (request.verb !== "list" || "end" in request.request) throw new Error("no list");
  return request.request;
};

describe("unread mail of a replaced session", () => {
  test("SU1: comes before the session's own, which a live copy had announced", () => {
    const rig = after(TAKEN).answer("mail", pageOf({ [A]: 20 }, some(A, 1, 20), { more: true }));
    comes(rig, mailOf(OWN, 1));
    handlesAll(rig).answer("mail", pageOf({ [A]: 20, [OWN]: 1 }, [mailOf(OWN, 1)]));
    expect(shown(rig)).toEqual([...ids(A, 1, 20), "own1"]);
  });

  test("SU1: what fan-out still adds holds the own mail only until a page names the own mailbox", () => {
    const rig = after(TAKEN).answer("mail", pageOf({ [A]: 0 }, [], { retry_after_ms: 5_000 }));
    comes(rig, mailOf(OWN, 1));
    expect(shown(rig)).toEqual([]);
    rig.advance(5_000).answer("mail", pageOf({ [A]: 0, [OWN]: 1 }, [mailOf(OWN, 1)]));
    expect(shown(rig)).toEqual(["own1"]);
    beat(rig, names({ [A]: 2, [OWN]: 1 }));
    rig.answer("mail", pageOf({ [A]: 2, [OWN]: 1 }, some(A, 1, 2)));
    expect(shown(rig)).toEqual(["own1", "A1", "A2"]);
  });

  test("SU2: a heartbeat names it while the host is full, and it still comes before own copies that wait", () => {
    const rig = after({}).answer("mail", pageOf({ [OWN]: 20 }, some(OWN, 1, 20)));
    beat(rig, names({ [A]: 20, [OWN]: 20 }));
    rig.advance(120_000);
    expect(shown(rig)).toEqual(ids(OWN, 1, 16));
    handles(rig, "own1", "own2");
    rig.answer("mail", pageOf({ [A]: 20 }, some(A, 1, 20), { more: true }));
    handlesAll(rig).answer("mail", pageOf({ [A]: 20, [OWN]: 20 }, some(OWN, 17, 20)));
    expect(shown(rig)).toEqual([...ids(OWN, 1, 16), ...ids(A, 1, 20), ...ids(OWN, 17, 20)]);
  });

  test("SU4: goes on beside the answer of a heartbeat that went out before the list", () => {
    const rig = withOptions({ changes: [], isNew: false, replaced: [{ session: A }] });
    rig.event({ kind: "up" }).run();
    const fence = heartbeatFence(rig.state, rig.now);
    rig.answer("list", { ...STORED, replaced: new Map([[A, { status: "taken" }]]) });
    rig.answer("mail", pageOf({ [A]: 20 }, some(A, 1, 20)));
    rig.event({ kind: "heartbeat", fence, mail: names({ [OWN]: 0 }) }).run();
    expect(shown(handlesAll(rig))).toEqual(ids(A, 1, 20));
  });

  test("SU5: one that the host puts off holds the own mail too", () => {
    const rig = after(TAKEN).answer(
      "mail",
      pageOf({ [A]: 2, [OWN]: 1 }, [...some(A, 1, 2), mailOf(OWN, 1)])
    );
    handles(rig, "A1");
    rig.word("A2", "not-now").word("own1", "not-now");
    const before = rig.given().length;
    rig.advance(rig.now + 60_000);
    expect(shown(rig).slice(before)).toEqual(["A2", "own1"]);
  });

  test("SU8: comes once the service names the session, which was alive before", () => {
    const rig = after({ [A]: { status: "later" } });
    saveAll(rig);
    expect(told(rig)).toEqual([{ session: A, answer: "later" }]);
    rig.answer("mail", pageOf({ [OWN]: 1 }, [mailOf(OWN, 1)]));
    handles(rig, "own1");
    beat(rig, names({ [A]: 3, [OWN]: 1 }));
    rig.answer("mail", pageOf({ [A]: 3, [OWN]: 1 }, some(A, 1, 3)));
    expect(items(rig).map(({ mail, from }) => [mail.message_id, from])).toEqual([
      ["own1", undefined],
      ["A1", A],
      ["A2", A],
      ["A3", A],
    ]);
  });

  test("SU9: carries the service's word on whether another session has handled it", () => {
    const rig = after(TAKEN).answer(
      "mail",
      pageOf(
        { [A]: 3 },
        (["no", "yes", "maybe"] as const).map((word, at) =>
          mailOf(A, at + 1, { handled_elsewhere: word })
        )
      )
    );
    expect(items(rig).map(({ handledElsewhere }) => handledElsewhere)).toEqual([
      undefined,
      "yes",
      "maybe",
    ]);
  });

  test("SU13: goes on where a heartbeat says unknown and a receipt is to go again", () => {
    const rig = after(TAKEN).answer("mail", pageOf({ [A]: 60 }, some(A, 1, 60)));
    beat(rig, { state: "unknown", retry_after_ms: 1_000 });
    handles(rig, "A1");
    const refusal = { code: "unavailable", retry_after_ms: 1_000 };
    answerTo(rig, rig.last("receipt"), { refusal });
    rig.advance(rig.now + 2_000);
    expect(shown(handlesAll(rig))).toEqual(ids(A, 1, 60));
  });
});

test("SU20: one receipt has a place for each mailbox, and a handled copy frees its slot by its own place alone", () => {
  const rig = after(TAKEN).answer(
    "mail",
    pageOf({ [A]: 20, [OWN]: 50 }, [...some(A, 10, 20), ...some(OWN, 50, 60)])
  );
  const before = shown(rig).length;
  expect(before).toBe(16);
  handles(rig, "A10", "A12", "own50");
  expect(shown(rig)).toHaveLength(before + 1);
  ack(rig);
  ack(rig);
  expect(placesOf(rig)).toEqual({ A: 10, own: 50 });
  expect(shown(rig)).toHaveLength(before + 2);
  handles(rig, "A11");
  ack(rig);
  expect(placesOf(rig)).toEqual({ A: 12, own: 50 });
  expect(shown(rig)).toHaveLength(before + 4);
});

test("SU24: own live copies that come before the first page go out once, after the inherited mail", () => {
  const rig = after({}).answer("mail", pageOf({ [OWN]: 0 }));
  beat(rig, names({ [A]: 2, [OWN]: 0 }));
  for (const mail of some(OWN, 1, 3)) comes(rig, mail);
  rig.advance(3_000).answer("mail", pageOf({ [A]: 2 }, some(A, 1, 2), { more: true }));
  handlesAll(rig).answer("mail", pageOf({ [A]: 2, [OWN]: 3 }, some(OWN, 1, 3)));
  expect(shown(rig)).toEqual(["A1", "A2", "own1", "own2", "own3"]);
});

test("SU28: after a reconnect each mailbox stays out of the reads until a page names it", () => {
  const mail = [...some(A, 11, 20), ...some(OWN, 50, 60)];
  const rig = after(TAKEN).answer("mail", pageOf({ [A]: 20, [OWN]: 60 }, mail));
  rig.event({ kind: "down" }).word("A11", "not-now").event({ kind: "up" }).run();
  rig.advance(60_000);
  expect(afterOf(rig)).toEqual({});
  rig.answer("mail", pageOf({ [A]: 14 }, some(A, 11, 14), { retry_after_ms: 1_000 }));
  handles(rig, "own50");
  rig.advance(rig.now + 2_000);
  expect(afterOf(rig)).toEqual({ A: 14 });
  rig.answer("mail", pageOf({ [A]: 20, [OWN]: 60 }, [...some(A, 15, 20), ...some(OWN, 50, 60)]));
  rig.advance(rig.now + 60_000);
  handlesAll(rig);
  const first = [...ids(A, 11, 20), ...ids(OWN, 50, 55)];
  expect(shown(rig)).toEqual([...first, "A11", ...ids(OWN, 56, 60)]);
});

test("SU32: ids that an earlier session handled take no slot before their turn, and none is shown", () => {
  const rig = after(TAKEN, { handledBefore: ids(A, 2, 41) });
  rig.answer("mail", pageOf({ [A]: 45 }, some(A, 1, 45)));
  expect(shown(rig)).toEqual(["A1"]);
  expect(shown(handlesAll(rig))).toEqual(["A1", ...ids(A, 42, 45)]);
  expect(placesOf(rig)).toEqual({ A: 45 });
});

describe("the names of replaced sessions", () => {
  test("SU16: each without an answer goes with every sign-in, also after a crash", () => {
    const replaced = [{ session: B }, { session: A }];
    const rig = withOptions({ changes: [], isNew: false, replaced });
    rig.event({ kind: "up" }).run();
    expect(listOf(rig).replaces).toEqual([B, A]);
    reconnect(rig);
    expect(listOf(rig).replaces).toEqual([B, A]);
  });

  test("SU6: one with an answer goes again only where the service asks for all, and only another answer is told", () => {
    const replaced = [
      { session: B, answer: "taken" },
      { session: A, answer: "held", by: B },
    ] as const;
    const rig = withOptions({ changes: [], isNew: false, replaced });
    rig.event({ kind: "up" }).run();
    expect(listOf(rig)).not.toHaveProperty("replaces");
    rig.answer("list", STORED);
    beat(rig, { ...names({ [OWN]: 0 }), replaces_wanted: true });
    expect(listOf(rig)).toMatchObject({ start: true, replaces: [B, A] });
    rig.answer("list", {
      ...STORED,
      replaced: new Map([
        [B, { status: "taken" }],
        [A, { status: "held", by: B }],
      ]),
    });
    expect(told(rig)).toEqual([]);
  });

  test("SU6: a new session names one with an answer too, since the service will not ask it", () => {
    const replaced = [{ session: B }, { session: A, answer: "taken" }] as const;
    const rig = withOptions({ changes: [], isNew: true, replaced });
    rig.event({ kind: "up" }).run();
    expect(listOf(rig)).toMatchObject({ start: true, replaces: [B, A] });
  });

  test("SU6: where one has an answer and another none, the sign-in names neither, and the other goes alone at once", () => {
    const replaced = [{ session: B }, { session: A, answer: "later" }] as const;
    const rig = withOptions({ changes: [], isNew: false, replaced });
    rig.event({ kind: "up" }).run();
    expect(listOf(rig)).toMatchObject({ start: true });
    expect(listOf(rig)).not.toHaveProperty("replaces");
    rig.answer("list", STORED);
    expect(listOf(rig)).toMatchObject({ start: false, replaces: [B] });
    rig.answer("mail", pageOf({ [OWN]: 1 }, [mailOf(OWN, 1)]));
    expect(shown(rig)).toEqual([]);
    rig.answer("list", { ...STORED, replaced: new Map([[B, { status: "taken" }]]) });
    beat(rig, { ...names({ [OWN]: 1 }), replaces_wanted: true });
    expect(listOf(rig)).toMatchObject({ start: true, replaces: [B, A] });
  });

  test("SU34: the own mail waits for a name that the sign-in left out, and for a minute at most", () => {
    const replaced = [{ session: B }, { session: A, answer: "later" }] as const;
    const rig = withOptions({ changes: [], isNew: false, replaced });
    rig.event({ kind: "up" }).run().answer("list", STORED);
    rig.answer("mail", pageOf({ [OWN]: 1 }, [mailOf(OWN, 1)]));
    rig.advance(59_999);
    expect(shown(rig)).toEqual([]);
    rig.advance(60_000);
    expect(shown(rig)).toEqual(["own1"]);
  });

  test("rule 15: a session without names answers the service's question with none", () => {
    const rig = after({});
    beat(rig, { ...names({ [OWN]: 0 }), replaces_wanted: true });
    expect(listOf(rig)).toMatchObject({ start: true, replaces: [] });
  });

  test("SU34: one that is to go again goes alone at its time, and holds the own mail for a minute at most", () => {
    const again = { status: "try_again", retry_after_ms: 5_000 } as const;
    const rig = after({ [A]: { status: "taken" }, [B]: again });
    saveAll(rig);
    expect(told(rig)).toEqual([{ session: A, answer: "taken" }]);
    rig.answer("mail", pageOf({ [A]: 1, [OWN]: 1 }, [mailOf(A, 1), mailOf(OWN, 1)]));
    for (let now = 5_000; now < 60_000; now += 5_000) {
      rig.advance(now);
      expect(listOf(rig)).toMatchObject({ start: false, add: [], remove: [], replaces: [B] });
      rig.answer("list", { ...STORED, replaced: new Map([[B, again]]) });
    }
    expect(shown(rig)).toEqual(["A1"]);
    rig.advance(60_000);
    expect(shown(rig)).toEqual(["A1", "own1"]);
  });

  test("SU26: a whole list names each, whatever its answer was, and only the new one is told", () => {
    const replaced = [{ session: B, answer: "taken" }, { session: A }] as const;
    const rig = withOptions({ changes: [], isNew: false, replaced });
    rig.event({ kind: "up" }).run().answer("list", { status: "no_list", last_write: null });
    saveAll(rig);
    rig.event({ kind: "whole", words: [] }).run();
    expect(listOf(rig)).toMatchObject({ whole: true, replaces: [B, A] });
    const unknown = { status: "unknown" } as const;
    const answers = new Map([B, A].map((one) => [one, unknown]));
    for (let times = 0; times < 2; times++) {
      rig.answer("list", { ...STORED, replaced: answers });
      saveAll(rig);
      beat(rig, { ...names({ [OWN]: 0 }), replaces_wanted: true });
    }
    expect(told(rig)).toEqual([B, A].map((one) => ({ session: one, answer: "unknown" })));
  });

  test("a name that no list can hold goes out in none, and the host hears that nothing is known of its mail", () => {
    const replaced = [{ session: "no name" }, { session: A }];
    const rig = withOptions({ changes: [], isNew: false, replaced });
    rig.event({ kind: "up" }).run();
    expect(listOf(rig).replaces).toEqual([A]);
    rig.answer("list", { ...STORED, replaced: new Map(Object.entries(TAKEN)) });
    expect(told(rig)).toEqual([
      { session: "no name", answer: "unknown" },
      { session: A, answer: "taken" },
    ]);
  });

  test("SU37: a changed settles no name, which goes again with the next list", () => {
    const again = { status: "try_again", retry_after_ms: 5_000 } as const;
    const rig = after({ [A]: again });
    rig.advance(5_000).answer("list", { status: "changed", context_id: "c", list: listAt(2n) });
    saveAll(rig);
    expect(listOf(rig)).toMatchObject({
      start: false,
      base: { list_seq: 2n },
      replaces: [A],
    });
  });

  test("SU37: a name that is due ends the pause of a session whose list another program keeps changing", () => {
    const replaced = new Map([[A, { status: "try_again", retry_after_ms: 60_000 } as const]]);
    const started = withOptions({ changes: [], isNew: false, replaced: [{ session: A }] });
    started
      .event({ kind: "up", under: own })
      .run()
      .answer("list", { ...STORED, replaced });
    const rig = contended(other, [], started.answer("mail", page()));
    const lists = rig.calls("list").length;
    rig.advance(59_999);
    expect([signIns(rig), rig.calls("list").length]).toEqual([1, lists]);
    rig.advance(60_000);
    expect([signIns(rig), rig.calls("list").length]).toEqual([2, lists]);
    signedIn(rig);
    expect(listOf(rig)).toMatchObject({ start: false, base: { list_seq: 4n }, replaces: [A] });
  });

  test("SU23: the host hears of sessions that are left out once for each count and time", () => {
    const rig = after({});
    for (const [left_out, left_out_since] of [
      [12n, 1_000],
      [12n, 1_000],
      [13n, 2_000],
      [0n, undefined],
    ] as const) {
      beat(rig, { ...names({ [OWN]: 0 }), replaces_wanted: true });
      const since = left_out_since === undefined ? {} : { left_out_since };
      rig.answer("list", { ...STORED, list: { ...listAt(1n), left_out, ...since } });
      saveAll(rig);
    }
    expect(saves(rig).flatMap(({ news: { leftOut = [] } }) => leftOut)).toEqual([
      { count: 12, since: 1_000 },
      { count: 13, since: 2_000 },
    ]);
  });
});
