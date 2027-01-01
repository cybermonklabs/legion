import { describe, expect, test } from "bun:test";
import {
  ack,
  answerTo,
  beat,
  comes,
  copy,
  currentReceipt,
  gap,
  idle,
  known,
  messages,
  page,
  Rig,
  reconnect,
  STORED,
  saveAll,
  session,
} from "../../test/native/session-bench";
import { heartbeatFence, openCalls } from "../native/session";

test("RD1: exactly one page is buffered and each next page waits for delivery", () => {
  const rig = new Rig().start();
  const copies = (start: number, count: number) =>
    Array.from({ length: count }, (_, at) => copy(start + at));
  rig.answer("mail", page(copies(1, 100), 100n, { more: true }));
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(250n) })
    .run();
  expect(rig.calls("mail")).toHaveLength(1);
  for (let seq = 1; seq <= 100; seq++) {
    expect(
      rig.state.row.entries.filter(({ place }) => place.kind === "open").length
    ).toBeLessThanOrEqual(16);
    rig.word(`m${seq}`, "handled");
  }
  expect(rig.calls("mail")).toHaveLength(2);
  rig.answer("mail", page(copies(101, 100), 200n, { more: true }));
  for (let seq = 101; seq <= 200; seq++) {
    expect(
      rig.state.row.entries.filter(({ place }) => place.kind === "open").length
    ).toBeLessThanOrEqual(16);
    rig.word(`m${seq}`, "handled");
  }
  expect(rig.calls("mail")).toHaveLength(3);
  rig.answer("mail", page(copies(201, 50), 250n));
  for (let seq = 201; seq <= 250; seq++) {
    expect(
      rig.state.row.entries.filter(({ place }) => place.kind === "open").length
    ).toBeLessThanOrEqual(16);
    rig.word(`m${seq}`, "handled");
  }
  expect(messages(rig)).toHaveLength(250);
  expect(rig.state.row.entries).toEqual([]);
  expect(rig.calls("mail")).toHaveLength(3);
});

test("RD2: page wait drops live mail and delays the next read for three seconds", () => {
  const rig = idle()
    .event({ kind: "heartbeat", fence: heartbeatFence(idle().state, 0), mail: known(2n) })
    .run();
  rig.answer("mail", page([], 0n, { retry_after_ms: 3000 }));
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(2) } }).run();
  expect(messages(rig)).toEqual([]);
  const count = rig.calls("mail").length;
  rig.advance(2999);
  expect(rig.calls("mail")).toHaveLength(count);
  rig.advance(3000).answer("mail", page([copy(1), copy(2)]));
  expect(messages(rig)).toEqual(["m1", "m2"]);
});

const numberedRead = () => {
  const rig = idle();
  return rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(1n) })
    .run();
};

for (const [fault, isFirst, broken] of [
  ["more", false, page([], 0n, { more: true })],
  ["missing-through", true, page([], 0n, { through: new Map() })],
  ["more with an empty through", true, page([], 0n, { through: new Map(), more: true })],
] as const) {
  test(`RD3: ${fault} unreadable pages pause and report mail silence after two minutes`, () => {
    const rig = isFirst ? new Rig().start() : numberedRead();
    const before = rig.calls("mail").length - 1;
    for (const now of [0, 5000, 15_000, 35_000, 65_000, 95_000, 125_000])
      rig.advance(now).answer("mail", broken);
    expect(rig.given()).toEqual([]);
    expect(rig.calls("mail")).toHaveLength(before + 7);
    expect(
      rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-silent")
    ).toEqual([{ kind: "tell", notice: { kind: "mail-silent", since: 0 } }]);
  });
}

for (const through of [0n, 5n])
  test(`RD3: a first page that says more and ends at ${through} counts, and its repetition does not`, () => {
    const rig = new Rig().start();
    const again = page([], through, { more: true });
    rig.answer("mail", again);
    expect(rig.calls("mail")).toHaveLength(2);
    rig.answer("mail", again).advance(4_999);
    expect(rig.calls("mail")).toHaveLength(2);
    rig.advance(5_000);
    expect(rig.calls("mail")).toHaveLength(3);
  });

test("RD4: a put-off current copy returns from memory after the later calls end", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3), copy(4), copy(5)]));
  rig.word("m2", "not-now");
  for (const id of ["m5", "m4", "m3"]) rig.word(id, "not-now");
  rig.advance(4999);
  expect(messages(rig)).toHaveLength(5);
  rig.advance(5000);
  expect(messages(rig).slice(5)).toEqual(["m2", "m3", "m4", "m5"]);
  expect(rig.calls("mail")).toHaveLength(1);
});

test("RD4: completing all put-off copies leaves live delivery free", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.word("m1", "not-now");
  const held = rig.given()[0];
  if (held?.kind !== "give") throw new Error("no give");
  rig.event({ kind: "word", call: held.call, word: "handled" }).run();
  rig.advance(5000).word("m1", "handled");
  ack(rig);
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(2) } }).run();
  expect(messages(rig)).toEqual(["m1", "m1", "m2"]);
  expect(rig.calls("mail")).toHaveLength(1);
});

describe("RD13: the answer to a read of a mailbox that was left changes nothing", () => {
  const notices = (rig: Rig) =>
    rig.acts.flatMap((act) => (act.kind === "tell" ? [act.notice] : []));
  const left = () => {
    const rig = beat(idle(), known(1n));
    const old = rig.last("mail");
    const reads = rig.calls("mail").length;
    beat(rig, { ...known(1n), mailbox_id: "m2" });
    expect(rig.calls("mail")).toHaveLength(reads);
    return { rig, old, reads };
  };
  const refusal = { code: "bad_request" } as const;

  test("bad_request is not told, and the new mailbox is read at once", () => {
    const { rig, old, reads } = left();
    answerTo(rig, old, { refusal });
    expect(rig.calls("mail")).toHaveLength(reads + 1);
    expect(rig.last("mail").request.request).toMatchObject({ mailbox_id: "m2" });
    rig.answer("mail", page([copy(1)], 1n, { mailbox_id: "m2" }));
    expect(messages(rig)).toEqual(["m1"]);
    expect(notices(rig)).toEqual([]);
  });

  test.each(["bad_request", "no_list"])(
    "%s after two reads that found no list leaves no pause to the read of the new mailbox",
    (code) => {
      const rig = idle();
      saveAll(rig);
      beat(rig, known(1n));
      const readIsOut = () => {
        while (!rig.state.attempts.some(({ kind }) => kind === "mail"))
          rig.advance(rig.now + 1_000);
        return rig.last("mail");
      };
      for (let nth = 0; nth < 2; nth += 1) {
        answerTo(rig, readIsOut(), { refusal: { code: "no_list" } });
        rig.event({ kind: "whole", words: [] }).run();
        rig.answer("list", STORED);
        saveAll(rig);
      }
      const old = readIsOut();
      beat(rig, { ...known(1n), mailbox_id: "m2" });
      answerTo(rig, old, { refusal: { code } });
      const isListLost = code === "no_list";
      if (isListLost) rig.event({ kind: "whole", words: [] }).run().answer("list", STORED);
      saveAll(rig);
      expect(rig.last("mail").call).toBeGreaterThan(old.call);
      expect(rig.last("mail").request.request).toMatchObject({ mailbox_id: "m2" });
      expect(notices(rig)).toEqual([]);
    }
  );

  test("bad_request to its receipt is not told, and the receipt for the new mailbox goes at once", () => {
    const rig = idle();
    saveAll(rig);
    comes(rig, copy(1)).word("m1", "handled");
    const old = rig.last("receipt");
    beat(rig, { ...known(1n), mailbox_id: "m2" });
    answerTo(rig, old, { refusal });
    rig.answer("mail", page([copy(1)], 1n, { mailbox_id: "m2" }));
    expect(rig.last("receipt").call).toBeGreaterThan(old.call);
    expect(currentReceipt(rig)).toMatchObject({ mailbox_id: "m2" });
    expect(notices(rig)).toEqual([]);
  });

  test("bad_request to the read of the new mailbox is told, and the read rests", () => {
    const { rig, old, reads } = left();
    answerTo(rig, old, { refusal });
    answerTo(rig, rig.last("mail"), { refusal });
    expect(notices(rig)).toEqual([{ kind: "call-unfit", call: "mail" }]);
    expect(rig.advance(60_000).calls("mail")).toHaveLength(reads + 1);
  });
});

describe("RD8: a read that the service calls wrong rests, though the host has put a message off since it went out", () => {
  const rests = (rig: Rig) => {
    const reads = rig.calls("mail").length;
    rig.word("m1", "not-now");
    answerTo(rig, rig.last("mail"), { refusal: { code: "bad_request" } });
    expect(rig.acts).toContainEqual({ kind: "tell", notice: { kind: "call-unfit", call: "mail" } });
    expect(rig.advance(60_000).calls("mail")).toHaveLength(reads);
  };

  test("the first read of a connection", () => rests(reconnect(comes(idle(), copy(1)))));

  test("also where a heartbeat has named an earlier mailbox meanwhile", () => {
    const rig = beat(idle(), { ...known(), mailbox_id: "m2" });
    rig.answer("mail", page([copy(1)], 1n, { mailbox_id: "m2" }));
    rests(beat(reconnect(rig), known()));
  });
});

test("RD8: a page that has come answers each try of its read, so bad_request to the other one counts for nothing", () => {
  const rig = beat(idle(), known(1n));
  const older = rig.last("mail");
  const newer = rig.advance(5_000).last("mail");
  expect(newer.call).toBeGreaterThan(older.call);
  answerTo(rig, older, { result: page([copy(1)]) });
  answerTo(rig, newer, { refusal: { code: "bad_request" } });
  expect(rig.acts.filter(({ kind }) => kind === "tell")).toEqual([]);
  const reads = rig.calls("mail").length;
  expect(beat(rig, known(2n)).calls("mail")).toHaveLength(reads + 1);
});

describe("rule 11: once a page has come, the pause of a useless answer to another try of its read is over", () => {
  const tries = () => {
    const rig = beat(idle(), known(2n));
    const [older, middle, newest] = [0, 5_000, 15_000].map((ms) => rig.advance(ms).last("mail"));
    if (older === undefined || middle === undefined || newest === undefined)
      throw new Error("reads");
    return { rig, older, middle, newest };
  };

  const paused = () => {
    const { rig, older, middle, newest } = tries();
    answerTo(rig, newest, { result: page([], 2n, { mailbox_id: "m9" }) });
    return { rig, older, middle, sent: rig.calls("mail").length };
  };

  test("so the read of a mailbox that the last try names goes at once", () => {
    const { rig, older, middle, sent } = paused();
    answerTo(rig, older, { result: page([], 2n) });
    answerTo(rig, middle, { refusal: { code: "other_mailbox", mailbox_id: "m2" } });
    expect(rig.calls("mail")).toHaveLength(sent + 1);
  });

  test("so the next page is asked for at once, and only once where the last try has the same page", () => {
    const { rig, older, middle, sent } = paused();
    answerTo(rig, older, { result: page([], 1n, { more: true }) });
    expect(rig.calls("mail")).toHaveLength(sent + 1);
    answerTo(rig, middle, { result: page([], 1n, { more: true }) });
    expect(rig.calls("mail")).toHaveLength(sent + 1);
  });

  test("also where that answer comes after the page, once the last try has its own", () => {
    const { rig, older, middle, newest } = tries();
    answerTo(rig, older, { result: page([], 1n, { more: true }) });
    answerTo(rig, newest, { result: page([], 2n, { mailbox_id: "m9" }) });
    const sent = rig.calls("mail").length;
    answerTo(rig, middle, { result: page([], 1n, { more: true }) });
    expect(rig.calls("mail")).toHaveLength(sent + 1);
  });

  test("so the next read goes when the wait is over that a page without a place names", () => {
    const { rig, older, middle, sent } = paused();
    const waits = { result: page([], 0n, { through: new Map(), retry_after_ms: 1_000 }) };
    answerTo(rig, older, waits);
    answerTo(rig, middle, waits);
    expect(rig.advance(15_999).calls("mail")).toHaveLength(sent);
    expect(rig.advance(16_000).calls("mail")).toHaveLength(sent + 1);
  });
});

test("RD8: bad_request unblocks on the regular heartbeat and tells once", () => {
  const rig = new Rig().start();
  const call = rig.last("mail");
  rig
    .event({
      kind: "answer",
      call: call.call,
      answer: { request_id: "x", refusal: { code: "bad_request" } },
    })
    .run();
  rig.advance(10_000);
  expect(rig.calls("mail")).toHaveLength(1);
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(1n) })
    .run();
  expect(rig.calls("mail")).toHaveLength(1);
  const fence = heartbeatFence(rig.state, rig.now);
  rig.event({ kind: "beat" }).run();
  expect(rig.calls("mail")).toHaveLength(2);
  rig.event({ kind: "heartbeat", fence, mail: known(1n) }).run();
  expect(rig.calls("mail")).toHaveLength(2);
  expect(
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "call-unfit")
  ).toHaveLength(1);
  rig.answer("mail", page([copy(1)]));
  expect(messages(rig)).toEqual(["m1"]);
});

test("RD9: expired open copies retain their own receipt holds after an empty first page", () => {
  const rig = new Rig().start().answer("mail", page([copy(5), copy(6), copy(7)]));
  rig.now = 73 * 3_600_000;
  reconnect(rig).answer("mail", page([], 43n, { gaps: [gap()] }));
  rig.word("m5", "handled");
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(5n);
  ack(rig).word("m6", "handled");
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(6n);
  ack(rig).word("m7", "handled");
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(43n);
  expect(messages(rig)).toEqual(["m5", "m6", "m7"]);
});

test("RD9: a gap beside seventy-three-hour open calls does not cancel them", () => {
  const rig = new Rig().start().answer("mail", page([copy(5), copy(6), copy(7)]));
  rig
    .advance(73 * 3_600_000)
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(7n), gaps: true },
    })
    .run();
  rig.answer("mail", page([], 7n, { gaps: [gap()] }));
  expect(
    rig.state.row.entries.filter(({ item, place }) => place.kind === "open" && "mail" in item)
  ).toHaveLength(3);
  expect(rig.given().filter((act) => act.kind === "give" && act.item.kind === "gap")).toHaveLength(
    1
  );
  rig.word("m5", "handled");
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(5n);
  ack(rig);
  expect(rig.state.mailbox.answered?.seq).toBe(5n);
  reconnect(rig).answer("mail", page([copy(6), copy(7)], 7n));
  expect(messages(rig)).toEqual(["m5", "m6", "m7"]);
});

test("RD10: answered heartbeats and unavailable reads never count as mail progress", () => {
  const rig = new Rig().start();
  const silences = () =>
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-silent");
  for (let now = 0; now <= 7_200_000; now += 20_000) {
    rig.advance(now);
    expect(silences()).toHaveLength(now < 120_000 ? 0 : 1);
    const call = rig.last("mail");
    rig
      .event({
        kind: "answer",
        call: call.call,
        answer: { request_id: "x", refusal: { code: "unavailable", retry_after_ms: 20_000 } },
      })
      .run();
    const reads = rig.calls("mail").length;
    rig.advance(now + 19_999);
    expect(rig.calls("mail")).toHaveLength(reads);
    expect(rig.state.mailbox.reading).toBe("none");
    rig
      .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(1n) })
      .run();
    expect(silences()).toHaveLength(now + 19_999 < 120_000 ? 0 : 1);
  }
  expect(silences()).toEqual([{ kind: "tell", notice: { kind: "mail-silent", since: 0 } }]);
  rig.advance(7_220_000).answer("mail", page([copy(1)]));
  rig.word("m1", "handled");
  ack(rig);
  expect(rig.acts).toContainEqual({ kind: "tell", notice: { kind: "mail-answers" } });
});

test("RD11: an older page counts without freeing the repeat's wait for another page", () => {
  const rig = new Rig().start();
  const older = rig.last("mail");
  rig.advance(5000);
  const newer = rig.last("mail");
  const result = page([copy(1), copy(2)], 2n, { more: true });
  rig.event({ kind: "answer", call: older.call, answer: { request_id: "older", result } }).run();
  expect(rig.state.mailbox.number.seq).toBe(2n);
  expect(rig.calls("mail")).toHaveLength(2);
  expect(openCalls(rig.state).has(newer.call)).toBe(true);
  rig.event({ kind: "answer", call: newer.call, answer: { request_id: "newer", result } }).run();
  expect(rig.calls("mail")).toHaveLength(3);
});

test("RD11: a late numbered page cannot undo a receipted live advance", () => {
  const rig = new Rig().start().answer("mail", page([], 10n));
  ack(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(10n), gaps: true },
    })
    .run();
  const read = rig.last("mail");
  rig
    .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(11) } })
    .run()
    .word("m11", "handled");
  ack(rig);
  rig
    .event({
      kind: "answer",
      call: read.call,
      answer: { request_id: "old", result: page([], 10n) },
    })
    .run();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(12) } }).run();
  expect(messages(rig)).toEqual(["m11", "m12"]);
  expect(rig.calls("mail")).toHaveLength(2);
});
