import { expect, test } from "bun:test";
import {
  ack,
  copy,
  currentReceipt,
  gap,
  idle,
  known,
  messages,
  page,
  Rig,
  reconnect,
  session,
} from "../../test/native/session-bench";
import { heartbeatFence, openCalls } from "../native/session";

test("RD1: exactly one page is buffered and each next page waits for delivery", () => {
  const rig = new Rig().start();
  const copies = (start: number, count: number) =>
    Array.from({ length: count }, (_, at) => copy(start + at));
  rig.answer("mail", page(copies(1, 100), 100n, { more: true }));
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known(250n) }).run();
  expect(rig.calls("mail")).toHaveLength(1);
  for (let seq = 1; seq <= 100; seq++) rig.word(`m${seq}`, "handled");
  expect(rig.calls("mail")).toHaveLength(2);
  rig.answer("mail", page(copies(101, 100), 200n, { more: true }));
  for (let seq = 101; seq <= 200; seq++) rig.word(`m${seq}`, "handled");
  expect(rig.calls("mail")).toHaveLength(3);
  rig.answer("mail", page(copies(201, 50), 250n));
  for (let seq = 201; seq <= 250; seq++) rig.word(`m${seq}`, "handled");
  expect(messages(rig)).toHaveLength(250);
  expect(rig.state.row.entries).toEqual([]);
  expect(rig.calls("mail")).toHaveLength(3);
});

test("RD2: page wait drops live mail and delays the next read for three seconds", () => {
  const rig = idle()
    .event({ kind: "heartbeat", fence: heartbeatFence(idle().state), mail: known(2n) })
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

for (const fault of ["more", "missing-through"] as const) {
  test(`RD3: ${fault} unreadable pages pause and report mail silence after two minutes`, () => {
    const rig = new Rig().start();
    const broken =
      fault === "more" ? page([], 0n, { more: true }) : page([], 0n, { through: new Map() });
    for (const now of [0, 5000, 15_000, 35_000, 65_000, 95_000, 125_000])
      rig.advance(now).answer("mail", broken);
    expect(rig.given()).toEqual([]);
    expect(rig.calls("mail")).toHaveLength(7);
    expect(
      rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-silent")
    ).toEqual([{ kind: "tell", notice: { kind: "mail-silent", since: 0 } }]);
  });
}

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

test("RD5: an old put-off resets reading and holds the receipt below the dropped run", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3), copy(4), copy(5)]));
  reconnect(rig).answer("mail", page([copy(1), copy(2), copy(3), copy(4), copy(5)]));
  rig.word("m1", "handled");
  for (let seq = 2; seq <= 5; seq++) rig.word(`m${seq}`, "not-now");
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(6) } }).run();
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
  expect(messages(rig)).toHaveLength(5);
  rig.advance(5000);
  expect(rig.last("mail").request).toMatchObject({
    verb: "mail",
    request: expect.objectContaining({ after: new Map() }),
  });
  rig.answer("mail", page([copy(2), copy(3), copy(4), copy(5), copy(6)]));
  expect(messages(rig).slice(5)).toEqual(["m2", "m3", "m4", "m5", "m6"]);
});

test("RD5: gone copies beyond one page do not block the next page of their reread", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3)]));
  reconnect(rig).answer("mail", page([copy(1), copy(2), copy(3)]));
  rig.word("m3", "not-now").word("m2", "not-now").word("m1", "not-now");
  rig.advance(5000).answer("mail", page([], 1n, { more: true }));
  expect(rig.calls("mail")).toHaveLength(4);
  rig.answer("mail", page([copy(2), copy(3)]));
  expect(messages(rig).slice(3)).toEqual(["m2", "m3"]);
});

test("RD5: an old host put-off before the new first page waits then returns by that page", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3), copy(4), copy(5)]));
  reconnect(rig).word("m2", "not-now");
  const count = rig.calls("mail").length;
  rig.advance(4999);
  expect(messages(rig)).toHaveLength(5);
  expect(rig.calls("mail")).toHaveLength(count);
  rig.answer("mail", page([copy(1), copy(2), copy(3), copy(4), copy(5)]));
  rig.word("m5", "not-now").word("m4", "not-now").word("m3", "not-now");
  rig.advance(9999);
  expect(rig.last("mail").request).toMatchObject({
    request: expect.objectContaining({ after: new Map() }),
  });
});

test("RD6: a hidden server-unreadable copy returns by its id after reconnect", () => {
  const rig = new Rig().start().answer("mail", page([copy(5), copy(9)], 9n, { gaps: [gap()] }));
  reconnect(rig).answer("mail", page([copy(5), copy(7), copy(9)], 9n));
  expect(messages(rig)).toEqual(["m5", "m9", "m7"]);
});

test("RD7: a first read runs with a full row and a dropped page cannot block rereading", () => {
  const rig = new Rig(2).start().answer("mail", page([copy(1), copy(2)]));
  reconnect(rig);
  expect(rig.calls("mail")).toHaveLength(2);
  rig.answer("mail", page([copy(1), copy(2), copy(3), copy(4)]));
  rig.word("m1", "not-now").word("m2", "not-now");
  rig.advance(5000);
  expect(rig.calls("mail")).toHaveLength(3);
  expect(rig.last("mail").request).toMatchObject({
    verb: "mail",
    request: expect.objectContaining({ after: new Map() }),
  });
  rig.answer("mail", page([copy(1), copy(2), copy(3), copy(4)]));
  expect(messages(rig).slice(2)).toEqual(["m1", "m2"]);
});

test("RD7: sixteen open host calls do not delay the reconnect's first page for ten minutes", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page(Array.from({ length: 16 }, (_, n) => copy(n + 1))));
  reconnect(rig);
  expect(rig.calls("mail")).toHaveLength(2);
  rig.answer("mail", page([copy(17), copy(18), copy(19), copy(20)]));
  rig.advance(600_000);
  expect(messages(rig)).toHaveLength(16);
  rig.word("m1", "handled");
  expect(messages(rig).at(-1)).toBe("m17");
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
});

test("RD7: an old and a current copy put off together both return from the place in stored order", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  reconnect(rig).answer("mail", page([copy(1), copy(2)]));
  rig.word("m2", "not-now").word("m1", "not-now");
  rig.advance(5000);
  expect(messages(rig)).toEqual(["m1", "m2"]);
  rig.answer("mail", page([copy(1), copy(2)]));
  expect(messages(rig).slice(2)).toEqual(["m1", "m2"]);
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
    .event({ kind: "beat" })
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known(1n) })
    .run();
  expect(rig.calls("mail")).toHaveLength(2);
  expect(
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "call-unfit")
  ).toHaveLength(1);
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
      fence: heartbeatFence(rig.state),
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
});

test("RD10: answered heartbeats and unavailable reads never count as mail progress", () => {
  const rig = new Rig().start();
  for (let now = 0; now <= 140_000; now += 20_000) {
    rig.advance(now);
    const call = rig.last("mail");
    rig
      .event({
        kind: "answer",
        call: call.call,
        answer: { request_id: "x", refusal: { code: "unavailable", retry_after_ms: 20_000 } },
      })
      .run();
    expect(rig.state.mailbox.reading).toBe("none");
    rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known(1n) }).run();
  }
  expect(
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-silent")
  ).toEqual([{ kind: "tell", notice: { kind: "mail-silent", since: 0 } }]);
  rig.advance(160_000).answer("mail", page([copy(1)]));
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
      fence: heartbeatFence(rig.state),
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
