import { expect, test } from "bun:test";
import { hexId } from "../../test/native/hex-id";
import {
  ack,
  copy,
  known,
  messages,
  page,
  type Rig,
  saveAll,
} from "../../test/native/session-bench";
import {
  changed,
  contended,
  hear,
  other,
  own,
  running,
  signedIn,
  signIns,
  stored,
  third,
  wish,
} from "../../test/native/session-rights-bench";
import { heartbeatFence } from "../native/session";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;

function readsOn(rig: Rig, seq: number): void {
  const receipts = rig.calls("receipt").length;
  hear(rig, 9n, { newest: known(BigInt(seq)).newest }).answer("mail", page([copy(seq)]));
  expect(messages(rig).at(-1)).toBe(`m${seq}`);
  rig.word(`m${seq}`, "handled");
  expect(rig.calls("receipt")).toHaveLength(receipts + 1);
  rig.answer("receipt", {
    mailbox_id: "m1",
    log_id: "l1",
    places: new Map([
      [copy(seq).session, { seq: BigInt(seq), log_seq: BigInt(seq * 10), log_id: "l1" }],
    ]),
  });
}

test("FO24.1: another number is asked about at once inside the pause, and no more once a list of other rights is held", () => {
  const rig = signedIn(hear(running(), 2n).answer("list", changed(2n))).answer("list", stored(3n));
  saveAll(rig);
  const lists = rig.calls("list").length;
  hear(rig.advance(MINUTE), 4n);
  expect(signIns(rig)).toBe(1);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, base: { list_seq: 3n }, add: [], remove: [], saved: [] },
  });
  rig.answer("list", changed(4n));
  saveAll(rig);
  for (const [minute, list_seq] of [
    [2, 5n],
    [4, 4n],
    [6, 6n],
    [8, 6n],
  ] as const)
    hear(rig.advance(minute * MINUTE), list_seq);
  readsOn(rig, 1);
  rig.advance(10 * MINUTE - 1);
  expect(signIns(rig)).toBe(1);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  signedIn(rig.advance(10 * MINUTE));
  expect(signIns(rig)).toBe(2);
  expect(rig.calls("list")).toHaveLength(lists + 2);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, base: { list_seq: 4n }, add: [], remove: [], saved: [] },
  });
});

test("FO24.5: mail, reads and receipts go on long after the deadline while the token has no answer", () => {
  const rig = contended();
  const lists = rig.calls("list").length;
  readsOn(rig, 1);
  rig.advance(10 * MINUTE);
  for (const [minute, seq] of [
    [11, 2],
    [30, 3],
    [90, 4],
  ] as const)
    readsOn(rig.advance(minute * MINUTE), seq);
  expect(signIns(rig)).toBe(2);
  expect(rig.calls("list")).toHaveLength(lists);
  signedIn(rig);
  expect(rig.calls("list")).toHaveLength(lists + 1);
});

test("FO24.6: mail, reads and receipts go on while the due list has no answer, and it goes again with its one token", () => {
  const rig = signedIn(contended().advance(10 * MINUTE));
  const lists = rig.calls("list").length;
  rig.advance(rig.now + 4_999);
  expect(rig.calls("list")).toHaveLength(lists);
  rig.advance(rig.now + 1);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  for (const [minute, seq] of [
    [11, 1],
    [20, 2],
  ] as const)
    readsOn(rig.advance(minute * MINUTE), seq);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, base: { list_seq: 4n }, add: [], remove: [] },
  });
  expect(signIns(rig)).toBe(2);
});

test("FO24.7: for an hour beside a program that stores its list every five minutes, each due list is stored five seconds late", () => {
  const rig = running();
  const storedAt: number[] = [];
  let seq = 1n;
  let tokens = 0;
  let answered = rig.last("list").call;
  const serve = (): boolean => {
    if (signIns(rig) > tokens) {
      tokens += 1;
      signedIn(rig);
      return true;
    }
    const { call, request } = rig.last("list");
    if (call === answered || request.verb !== "list" || !("base" in request.request)) return false;
    answered = call;
    if (request.request.base?.list_seq === seq) {
      seq += 1n;
      storedAt.push(rig.now);
      rig.answer("list", stored(seq));
    } else rig.answer("list", changed(seq));
    saveAll(rig);
    return true;
  };
  for (let now = 1_000; now <= HOUR; now += 1_000) {
    if (now % (5 * MINUTE) === 0) seq += 1n;
    rig.advance(now);
    if (now % 90_000 === 0) hear(rig, seq);
    while (serve());
  }
  expect(storedAt).toEqual([360_000, 965_000, 1_570_000, 2_175_000, 2_780_000, 3_385_000]);
  expect(tokens).toBe(6);
});

test("FO24.2: rights that change inside the pause are installed at once, and the new pair has no pause yet", () => {
  const rig = contended();
  const lists = rig.calls("list").length;
  const next = { ...own, context_id: "e".repeat(64) };
  rig.advance(MINUTE).event({ kind: "rights", under: next }).event({ kind: "up", under: next });
  const reads = rig.run().calls("mail").length;
  expect(signIns(rig)).toBe(2);
  signedIn(rig);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: [] } });
  expect(rig.calls("mail")).toHaveLength(reads);
  rig.answer("list", stored(5n));
  saveAll(rig);
  expect(rig.calls("mail")).toHaveLength(reads + 1);
  hear(rig.advance(2 * MINUTE), 6n).answer("list", changed(6n, other));
  saveAll(rig);
  const signs = signIns(rig);
  rig.advance(11 * MINUTE - 1);
  expect(signIns(rig)).toBe(signs);
  rig.advance(11 * MINUTE);
  expect(signIns(rig)).toBe(signs + 1);
});

test("FO24.9: a heartbeat that says that no list is in force ends the ten minutes, and the topics are followed again at once", () => {
  const rig = contended(other, ["T"]).advance(2 * MINUTE);
  const lists = rig.calls("list").length;
  hear(rig, null);
  expect(signIns(rig)).toBe(2);
  expect(rig.calls("list")).toHaveLength(lists);
  signedIn(rig);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, base: { list_seq: 4n }, add: [], remove: [] },
  });
  hear(rig.answer("list", { status: "no_list", last_write: null }), null);
  saveAll(rig);
  expect(rig.last("list").request).toMatchObject({
    request: { start: true, whole: true, base: { list_seq: 4n }, add: ["T"] },
  });
  hear(rig, null).answer("list", stored(5n, ["T"]));
  saveAll(rig);
  expect(rig.state.follows.savedList).toMatchObject({ at: { listSeq: 5n }, topics: ["T"] });
  expect(rig.calls("list")).toHaveLength(lists + 2);
  expect(signIns(rig)).toBe(2);
});

test.each([
  { holder: "its own rights", context_id: own.context_id, asks: 1 },
  { holder: "other rights", context_id: other, asks: 0 },
])(
  "FO24.9: the held number with another write, while the list is one of $holder, brings $asks lists inside the pause",
  ({ context_id, asks }) => {
    const rig = contended(context_id, ["T"]).advance(2 * MINUTE);
    const lists = rig.calls("list").length;
    hear(rig, 4n, { list_write: hexId("another") });
    expect(rig.calls("list")).toHaveLength(lists + asks);
    if (asks > 0)
      expect(rig.last("list").request).toMatchObject({
        request: { start: false, whole: false, base: { list_seq: 4n, write: known().list_write } },
      });
  }
);

test("FO24.10: a heartbeat with another number ends no ten minutes", () => {
  const rig = contended().advance(2 * MINUTE);
  const lists = rig.calls("list").length;
  hear(rig, 5n).advance(10 * MINUTE - 1);
  expect(signIns(rig)).toBe(1);
  expect(rig.calls("list")).toHaveLength(lists);
  signedIn(rig.advance(10 * MINUTE));
  expect(signIns(rig)).toBe(2);
  expect(rig.calls("list")).toHaveLength(lists + 1);
});

test("FO24.11: a heartbeat that says again that no list is in force leaves the 30 seconds after the fourth changed", () => {
  const rig = signedIn(hear(contended().advance(2 * MINUTE), null));
  for (const [list_seq, pause] of [
    [5n, 5_000],
    [6n, 10_000],
    [7n, 20_000],
  ] as const) {
    saveAll(rig.answer("list", changed(list_seq)));
    rig.advance(rig.now + pause);
  }
  saveAll(rig.answer("list", changed(8n)));
  const lists = rig.calls("list").length;
  const until = rig.now + 30_000;
  hear(rig.advance(rig.now + 1_000), null).advance(until - 1);
  expect(rig.calls("list")).toHaveLength(lists);
  rig.advance(until);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, base: { list_seq: 8n }, add: [], remove: [] },
  });
  expect(signIns(rig)).toBe(2);
});

test("FO24.11: a wish of the agent ends that pause, and has pauses of its own from the second changed on", () => {
  const rig = signedIn(hear(contended().advance(2 * MINUTE), null));
  for (const [list_seq, pause] of [
    [5n, 5_000],
    [6n, 10_000],
    [7n, 1_000],
  ] as const) {
    saveAll(rig.answer("list", changed(list_seq)));
    rig.advance(rig.now + pause);
  }
  const { now } = rig;
  const base = () => rig.last("list").request;
  signedIn(rig.event(wish).run());
  expect(base()).toMatchObject({ request: { base: { list_seq: 7n } } });
  saveAll(rig.answer("list", changed(8n)));
  signedIn(rig);
  expect(base()).toMatchObject({ request: { base: { list_seq: 8n } } });
  saveAll(rig.answer("list", changed(9n)));
  signedIn(rig.advance(now + 4_999));
  expect(base()).toMatchObject({ request: { base: { list_seq: 8n } } });
  signedIn(rig.advance(now + 5_000));
  expect(base()).toMatchObject({ request: { base: { list_seq: 9n } } });
});

test("FO24.12: a heartbeat that says that no list is in force leaves a pause that the service has named", () => {
  const rig = signedIn(contended().advance(10 * MINUTE));
  const refusal = { code: "unavailable", retry_after_ms: MINUTE } as const;
  const { call } = rig.last("list");
  rig.event({ kind: "answer", call, answer: { request_id: "x", refusal } }).run();
  const lists = rig.calls("list").length;
  const until = rig.now + MINUTE;
  hear(rig.advance(rig.now + 1_000), null).advance(until - 1);
  expect(rig.calls("list")).toHaveLength(lists);
  rig.advance(until);
  expect(rig.calls("list")).toHaveLength(lists + 1);
});

test("FO24.13: a request that such a heartbeat made due stays due after a changed until it is stored, which begins the ten minutes", () => {
  const rig = signedIn(hear(contended().advance(2 * MINUTE), null));
  const lists = rig.calls("list").length;
  rig.random = () => 0.999;
  saveAll(rig.answer("list", changed(5n)));
  const retryAt = rig.now + 5_000 + Math.floor(1_250 * 0.999);
  rig.advance(retryAt - 1);
  expect(rig.calls("list")).toHaveLength(lists);
  rig.advance(retryAt);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, base: { list_seq: 5n }, add: [], remove: [] },
  });
  saveAll(rig.answer("list", stored(6n)));
  saveAll(hear(rig, 7n).answer("list", changed(7n)));
  rig.advance(retryAt + 10 * MINUTE - 1);
  expect(signIns(rig)).toBe(2);
  rig.advance(retryAt + 10 * MINUTE);
  expect(signIns(rig)).toBe(3);
});

test("FO24.14: such a heartbeat that went out before the last answer to a list makes nothing due", () => {
  const rig = signedIn(hear(running(), 2n).answer("list", changed(2n))).answer("list", stored(3n));
  saveAll(rig);
  hear(rig, 4n);
  const fence = heartbeatFence(rig.state, rig.now);
  saveAll(rig.answer("list", changed(4n)));
  const mail = { ...known(), list_seq: null };
  rig
    .advance(MINUTE)
    .event({ kind: "heartbeat", fence, mail })
    .advance(10 * MINUTE - 1);
  expect(signIns(rig)).toBe(1);
  rig.advance(10 * MINUTE);
  expect(signIns(rig)).toBe(2);
});

test("FO24.15: a heartbeat with a number that comes before the token leaves the request due", () => {
  const rig = hear(hear(contended().advance(2 * MINUTE), null), 6n);
  const lists = rig.calls("list").length;
  signedIn(rig);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(rig.last("list").request).toMatchObject({ request: { base: { list_seq: 4n } } });
});

test("FO24.16: such a heartbeat while the due list is out asks for no other list", () => {
  const rig = signedIn(contended().advance(10 * MINUTE));
  const lists = rig.calls("list").length;
  saveAll(hear(rig, null).answer("list", stored(5n)));
  expect(rig.calls("list")).toHaveLength(lists);
});

test("FO24.17: a changed that names a list under third rights leaves the ten minutes that run for those", () => {
  const rig = signedIn(contended(third)).answer("list", stored(5n));
  const storedAt = rig.now;
  saveAll(rig);
  saveAll(hear(rig, 6n).answer("list", changed(6n)));
  signedIn(hear(rig.advance(2 * MINUTE), null));
  saveAll(rig.answer("list", changed(7n, third)));
  const signs = signIns(rig);
  rig.advance(storedAt + 10 * MINUTE - 1);
  expect(signIns(rig)).toBe(signs);
  rig.advance(storedAt + 10 * MINUTE);
  expect(signIns(rig)).toBe(signs + 1);
});

test("a saved removal of a topic that has a newer one waiting for its save ends no ten minutes, and that save does", () => {
  const taken_off = new Map([["no_right", ["T"]]] as const);
  const rig = signedIn(contended(other, ["T"]).advance(10 * MINUTE));
  saveAll(hear(rig, 4n, { taken_off }));
  saveAll(rig.answer("list", changed(6n, other, ["T"])));
  expect(signIns(rig)).toBe(3);
  const lists = rig.calls("list").length;
  hear(rig, 6n, { taken_off });
  signedIn(rig);
  expect(rig.calls("list")).toHaveLength(lists);
  saveAll(rig);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, add: [], remove: [], saved: ["T"] },
  });
});

test("an end for good while a list is owed for other rights alone waits for the first page and sends the receipt after it", () => {
  const rig = contended().advance(2 * MINUTE);
  hear(rig, 9n, { newest: known(1n).newest }).answer("mail", page([copy(1)]));
  const receipts = rig.calls("receipt").length;
  const ends = () => rig.acts.filter(({ kind }) => kind === "end-presence").length;
  rig.event({ kind: "down" }).event({ kind: "up", under: own });
  rig.event({ kind: "end", withinMs: 20_000 }).run();
  rig.word("m1", "handled");
  expect(ends()).toBe(0);
  rig.answer("mail", page([copy(1)]));
  expect(rig.calls("receipt")).toHaveLength(receipts + 1);
  ack(rig);
  expect(ends()).toBe(1);
});

test.each([
  {
    what: "our whole list that is stored",
    end: (rig: Rig) => {
      saveAll(rig.answer("list", { status: "no_list", last_write: null }));
      return rig.answer("list", stored(5n));
    },
  },
  {
    what: "a changed that names a list under our own rights",
    end: (rig: Rig) => rig.answer("list", changed(5n, own.context_id)),
  },
])("FO24.18: $what ends what such a heartbeat said, so the ten minutes hold again", ({ end }) => {
  const rig = signedIn(hear(contended().advance(2 * MINUTE), null));
  saveAll(end(rig));
  saveAll(hear(rig, 6n).answer("list", changed(6n)));
  rig.advance(10 * MINUTE - 1);
  expect(signIns(rig)).toBe(2);
  rig.advance(10 * MINUTE);
  expect(signIns(rig)).toBe(3);
});

for (const [when, pause] of [
  ["at the same moment", 0],
  ["half a second later", 500],
  ["a minute later", MINUTE],
] as const) {
  function afterOtherNumber(): Rig {
    const rig = contended().advance(2 * MINUTE);
    const lists = rig.calls("list").length;
    hear(rig, 5n);
    expect(rig.calls("list")).toHaveLength(lists);
    expect(signIns(rig)).toBe(1);
    return rig.advance(rig.now + pause);
  }

  test(`FO24.19: after a heartbeat with another number, one that says ${when} that no list is in force makes the request due at once`, () => {
    const rig = afterOtherNumber();
    const lists = rig.calls("list").length;
    hear(rig, null);
    expect(signIns(rig)).toBe(2);
    expect(rig.calls("list")).toHaveLength(lists);
    signedIn(rig);
    expect(rig.calls("list")).toHaveLength(lists + 1);
    expect(rig.last("list").request).toMatchObject({
      request: { start: false, whole: false, base: { list_seq: 4n }, add: [], remove: [] },
    });
    saveAll(rig.answer("list", stored(6n)));
    hear(rig, 6n).advance(rig.now + HOUR);
    expect(rig.calls("list")).toHaveLength(lists + 1);
    expect(signIns(rig)).toBe(2);
  });

  test(`FO24.20: after a heartbeat with another number, one that names another log ${when} makes a start go at once`, () => {
    const rig = afterOtherNumber();
    const lists = rig.calls("list").length;
    hear(rig, 3n, { log_id: "l2" });
    expect(signIns(rig)).toBe(2);
    expect(rig.calls("list")).toHaveLength(lists);
    signedIn(rig);
    expect(rig.calls("list")).toHaveLength(lists + 1);
    expect(rig.last("list").request).toMatchObject({
      request: { start: true, whole: false, base: null, add: [], remove: [] },
    });
    const mine = stored(4n);
    saveAll(rig.answer("list", { ...mine, list: { ...mine.list, log_id: "l2" } }));
    hear(rig, 4n, { log_id: "l2" }).advance(rig.now + HOUR);
    expect(rig.calls("list")).toHaveLength(lists + 1);
    expect(signIns(rig)).toBe(2);
  });
}
