import { expect, test } from "bun:test";
import type { SessionMailGap } from "@legion/contracts/envoy-native";
import { heartbeatFence, heartbeatMail, newSession, status, textOf } from "../native/session";
import { copy, list, page, Rig, session } from "./native-session.test";
import { known } from "./native-session-step.test";

const zero = { seq: 0n, log_seq: 0n, log_id: "l1" };
const idle = (limit = 16) =>
  new Rig(limit)
    .start()
    .answer("mail", page())
    .answer("receipt", { mailbox_id: "m1", log_id: "l1", places: new Map([[session, zero]]) });
const messages = (rig: Rig) =>
  rig
    .given()
    .flatMap((act) =>
      act.kind === "give" && act.item.kind === "message" ? [act.item.mail.message_id] : []
    );
const currentReceipt = (rig: Rig) => {
  const act = rig.last("receipt");
  if (act.request.verb !== "receipt") throw new Error("not receipt");
  return act.request.request;
};
const ack = (rig: Rig) => {
  const receipt = currentReceipt(rig);
  return rig.answer("receipt", {
    mailbox_id: receipt.mailbox_id,
    log_id: receipt.log_id,
    places: receipt.places,
  });
};
const gap = (since = 10): SessionMailGap => ({ kind: "lost", session, mailbox_id: "m1", since });
const giveGap = (rig: Rig, word: "handled" | "not-now" | "never") => {
  const act = rig
    .given()
    .filter((act) => act.kind === "give" && act.item.kind === "gap")
    .at(-1);
  if (act?.kind !== "give") throw new Error("no gap");
  return rig.event({ kind: "word", call: act.call, word }).run();
};
const reconnect = (rig: Rig) => rig.event({ kind: "down" }).event({ kind: "up" }).run();

test("LV2: a hole drops live text, names reach, and honors the page wait", () => {
  const rig = new Rig().start().answer("mail", page([], 40n));
  ack(rig);
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(42) } }).run();
  expect(messages(rig)).toEqual([]);
  expect(rig.state.row.entries).toEqual([]);
  expect(rig.last("mail").request).toMatchObject({
    verb: "mail",
    request: { reach: 42n, after: new Map([[session, 40n]]) },
  });
  rig.answer("mail", page([], 40n, { retry_after_ms: 1000 }));
  const count = rig.calls("mail").length;
  rig.advance(999);
  expect(rig.calls("mail")).toHaveLength(count);
  rig.advance(1000).answer("mail", page([copy(41), copy(42)]));
  expect(messages(rig)).toEqual(["m41", "m42"]);
});

test("LV3: a lost last live message is recovered from heartbeat reach", () => {
  const rig = idle();
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known(1n) }).run();
  expect(rig.last("mail").request).toMatchObject({ verb: "mail", request: { reach: 1n } });
  rig.answer("mail", page([copy(1)]));
  expect(messages(rig)).toEqual(["m1"]);
});

test("LV4: full host calls drop live copies and coalesce one read after a slot opens", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page(Array.from({ length: 16 }, (_, at) => copy(at + 1))));
  for (let seq = 17; seq <= 20; seq++)
    rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(seq) } }).run();
  expect(rig.calls("mail")).toHaveLength(1);
  expect(messages(rig)).toHaveLength(16);
  expect(rig.state.row.entries).toHaveLength(16);
  rig.word("m1", "handled");
  expect(rig.calls("mail")).toHaveLength(2);
  expect(rig.last("mail").request).toMatchObject({ verb: "mail", request: { reach: 20n } });
  rig.answer("mail", page([copy(17), copy(18), copy(19), copy(20)]));
  expect(messages(rig).at(-1)).toBe("m17");
});

test("LV5: a partially delivered page holds back a fitting live copy", () => {
  const rig = new Rig(5)
    .start()
    .answer("mail", page(Array.from({ length: 20 }, (_, at) => copy(at + 1))));
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(21) } }).run();
  expect(messages(rig)).toEqual(["m1", "m2", "m3", "m4", "m5"]);
  for (let seq = 1; seq <= 16; seq++) rig.word(`m${seq}`, "handled");
  expect(messages(rig)).toEqual(Array.from({ length: 20 }, (_, at) => `m${at + 1}`));
  rig.answer("mail", page([copy(21)]));
  expect(messages(rig).at(-1)).toBe("m21");
});

test("LV11: a live gap is read and its notice precedes the following copy", () => {
  const rig = new Rig().start().answer("mail", page([], 40n));
  ack(rig);
  rig
    .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: { kind: "gap", seq: 41n } } })
    .run();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(42) } }).run();
  expect(rig.calls("refuse")).toEqual([]);
  expect(rig.given()).toEqual([]);
  rig.answer("mail", page([copy(42)], 42n, { gaps: [gap()] }));
  expect(rig.given().map((act) => (act.kind === "give" ? act.item.kind : ""))).toEqual([
    "gap",
    "message",
  ]);
});

test("LV12: a restored live identity replaces the in-flight read without either old reach", () => {
  const rig = new Rig().start().answer("mail", page([], 48_213n));
  ack(rig);
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(48_220) } }).run();
  const previousRead = rig.last("mail");
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m2", copy: copy(48_214) } }).run();
  expect(rig.calls("mail")).toHaveLength(2);
  rig
    .event({
      kind: "answer",
      call: previousRead.call,
      answer: { request_id: "old", result: page([], 48_220n) },
    })
    .run();
  expect(rig.last("mail").request).toEqual({ verb: "mail", request: { after: new Map() } });
  expect(messages(rig)).toEqual([]);
  expect(rig.state.mailbox.reach).toBe(0n);
});

test("LV12: other_mailbox discards the old read and sends an unnumbered one", () => {
  const rig = new Rig().start();
  const call = rig.last("mail");
  rig
    .event({
      kind: "answer",
      call: call.call,
      answer: { request_id: "x", refusal: { code: "other_mailbox", mailbox_id: "m2" } },
    })
    .run();
  expect(rig.calls("mail")).toHaveLength(2);
  expect(rig.last("mail").request).toEqual({ verb: "mail", request: { after: new Map() } });
});

test("LV13: reconnect retains open host calls and ignores late old read answers", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3)]));
  const old = rig.last("mail");
  reconnect(rig).answer("mail", page([copy(1), copy(2), copy(3), copy(4)]));
  rig
    .event({
      kind: "answer",
      call: old.call,
      answer: { request_id: "old", result: page([copy(4)]) },
    })
    .run();
  expect(messages(rig)).toEqual(["m1", "m2", "m3", "m4"]);
  expect(rig.calls("mail")).toHaveLength(2);
});

test("LV14: damaged live headers retain only a readable own mailbox number", () => {
  const rig = idle();
  rig.event({ kind: "live-unreadable", own: true }).run();
  expect(rig.calls("mail")).toHaveLength(1);
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  expect(messages(rig)).toEqual(["m1"]);
  rig.event({ kind: "live-unreadable", own: true, mailbox: { id: "m1", seq: 2n } }).run();
  expect(rig.calls("refuse")).toEqual([]);
  expect(rig.last("mail").request).toMatchObject({ verb: "mail", request: { reach: 2n } });
});

test("LV15: foreign live mailbox subjects change no number and start no read", () => {
  const rig = idle();
  rig.event({ kind: "live", own: false, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  expect(rig.given()).toEqual([]);
  expect(rig.calls("mail")).toHaveLength(1);
  expect(status(rig.state)).toMatchObject({ number: zero, reach: 0n, dropped: 1 });
});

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

test("RD5: an old put-off resets reading and holds the receipt below the dropped run", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3), copy(4), copy(5)]));
  reconnect(rig).answer("mail", page([copy(1), copy(2), copy(3), copy(4), copy(5)]));
  rig.word("m1", "handled");
  for (let seq = 2; seq <= 5; seq++) rig.word(`m${seq}`, "not-now");
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(6) } }).run();
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
  expect(messages(rig)).toHaveLength(5);
  rig.advance(5000);
  expect(rig.last("mail").request).toMatchObject({ verb: "mail", request: { after: new Map() } });
  rig.answer("mail", page([copy(2), copy(3), copy(4), copy(5), copy(6)]));
  expect(messages(rig).slice(5)).toEqual(["m2", "m3", "m4", "m5", "m6"]);
});

test("RD7: a first read runs with a full row and a dropped page cannot block rereading", () => {
  const rig = new Rig(2).start().answer("mail", page([copy(1), copy(2)]));
  reconnect(rig);
  expect(rig.calls("mail")).toHaveLength(2);
  rig.answer("mail", page([copy(1), copy(2), copy(3), copy(4)]));
  rig.word("m1", "not-now").word("m2", "not-now");
  rig.advance(5000);
  expect(rig.calls("mail")).toHaveLength(3);
  expect(rig.last("mail").request).toMatchObject({ verb: "mail", request: { after: new Map() } });
  rig.answer("mail", page([copy(1), copy(2), copy(3), copy(4)]));
  expect(messages(rig).slice(2)).toEqual(["m1", "m2"]);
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

test("GP1: gap heartbeats coalesce while held and stale pre-receipt gap answers count for nothing", () => {
  const rig = idle();
  const mail = { ...known(), gaps: true };
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail })
    .run()
    .answer("mail", page([], 0n, { gaps: [gap()] }));
  expect(rig.given().filter((act) => act.item.kind === "gap")).toHaveLength(1);
  const fence = heartbeatFence(rig.state);
  for (let n = 0; n < 5; n++) rig.event({ kind: "heartbeat", fence, mail }).run();
  expect(rig.calls("mail")).toHaveLength(2);
  giveGap(rig, "handled");
  expect(currentReceipt(rig).gaps).toEqual([gap()]);
  ack(rig);
  rig.event({ kind: "heartbeat", fence, mail }).run();
  expect(rig.calls("mail")).toHaveLength(2);
});

test("GP2: gap not-now and never both repeat after five seconds before buffered copies", () => {
  const rig = new Rig(2)
    .start()
    .answer("mail", page([copy(1), copy(2), copy(3)], 3n, { gaps: [gap()] }));
  expect(rig.given().map((act) => (act.kind === "give" ? act.item.kind : ""))).toEqual([
    "gap",
    "message",
  ]);
  rig.word("m1", "not-now");
  giveGap(rig, "not-now");
  rig.advance(5000);
  rig.word("m1", "not-now");
  giveGap(rig, "never");
  rig.advance(10_000);
  expect(rig.given().filter((act) => act.kind === "give" && act.item.kind === "gap")).toHaveLength(
    3
  );
  expect(messages(rig)).not.toContain("m2");
  expect(rig.calls("receipt")).toEqual([]);
});

test("GP3: successive unnumbered losses are distinguished by their since", () => {
  const rig = new Rig().start().answer("mail", page([], 0n, { gaps: [gap(10)] }));
  giveGap(rig, "handled");
  ack(rig);
  ack(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), gaps: true },
    })
    .run()
    .answer("mail", page([], 0n, { gaps: [gap(20)] }));
  expect(
    rig
      .given()
      .flatMap((act) =>
        act.kind === "give" && act.item.kind === "gap" ? [act.item.gap.since] : []
      )
  ).toEqual([10, 20]);
});

test("GP4: a receipt for a later message never confirms a gap the host has not saved", () => {
  const rig = new Rig().start().answer("mail", page([copy(42)], 42n, { gaps: [gap()] }));
  rig.word("m42", "handled");
  expect(currentReceipt(rig).gaps).toEqual([]);
  const restarted = new Rig().start().answer("mail", page([], 42n, { gaps: [gap()] }));
  expect(
    restarted.given().filter((act) => act.kind === "give" && act.item.kind === "gap")
  ).toHaveLength(1);
});

test("GP6: a future gap kind is shown unchanged ahead of the page's messages", () => {
  const value = { ...gap(), kind: "future_gap" };
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2)], 2n, { gaps: [value] }));
  expect(rig.given().map((act) => (act.kind === "give" ? act.item.kind : ""))).toEqual([
    "gap",
    "message",
    "message",
  ]);
  giveGap(rig, "handled");
  expect(currentReceipt(rig).gaps).toEqual([value]);
});

test("RC4: a timed-out receipt is replaced by one newest collected place", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3), copy(4)]));
  rig.word("m1", "handled").word("m2", "handled").word("m3", "handled").word("m4", "handled");
  expect(rig.calls("receipt")).toHaveLength(1);
  rig.advance(5000);
  expect(rig.calls("receipt")).toHaveLength(2);
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(4n);
});

test("RC5: a pending receipt never precedes the reconnect's first page", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2)]));
  rig.word("m1", "handled");
  reconnect(rig).word("m2", "not-now");
  expect(rig.calls("receipt")).toHaveLength(1);
  rig.answer("mail", page([copy(2)]));
  expect(rig.calls("receipt")).toHaveLength(1);
});

test("RC7: refusal is retried after a first page without another host call", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3)]));
  rig.word("m2", "never");
  expect(rig.calls("refuse")).toHaveLength(1);
  reconnect(rig);
  expect(rig.calls("refuse")).toHaveLength(1);
  rig.answer("mail", page([copy(1), copy(2), copy(3)]));
  expect(rig.calls("refuse")).toHaveLength(2);
  expect(messages(rig)).toEqual(["m1", "m2", "m3"]);
  rig.answer("refuse", { status: "not_here" });
  rig.word("m1", "handled").word("m3", "handled");
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(2n);
  ack(rig);
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(3n);
});

test("RC8: last handled is told before any message, once at the start", () => {
  const rig = new Rig()
    .start()
    .answer(
      "mail",
      page([copy(6)], 6n, { host_handled: { message_id: "known", log_id: "l1", log_seq: 900n } })
    );
  const told = rig.acts.findIndex(
    (act) => act.kind === "tell" && act.notice.kind === "last-handled"
  );
  const given = rig.acts.findIndex((act) => act.kind === "give");
  expect(told).toBeGreaterThan(-1);
  expect(told).toBeLessThan(given);
  reconnect(rig).answer(
    "mail",
    page([copy(6)], 6n, { host_handled: { message_id: "known", log_id: "l1", log_seq: 900n } })
  );
  expect(
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "last-handled")
  ).toHaveLength(1);
});

test("RI1: rights invalidate old work immediately and require an empty list before mail", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.event({ kind: "rights" }).run();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(2) } }).run();
  expect(messages(rig)).toEqual(["m1"]);
  rig.event({ kind: "up" }).run();
  expect(rig.last("list").request).toMatchObject({
    verb: "list",
    request: { add: [], remove: [] },
  });
  expect(rig.calls("mail")).toHaveLength(1);
  rig
    .answer("list", { status: "stored", list: { ...list, list_seq: 2n }, added: [], refused: [] })
    .answer("mail", page([copy(1), copy(2)]));
  expect(messages(rig)).toEqual(["m1", "m2"]);
});

test("RI8: buffered and put-off old-rights copies cannot return from memory", () => {
  const rig = new Rig(2).start().answer("mail", page([copy(1), copy(2), copy(3), copy(4)]));
  rig.word("m2", "not-now");
  rig.event({ kind: "rights" }).event({ kind: "up" }).run();
  rig
    .answer("list", { status: "stored", list, added: [], refused: [] })
    .answer("mail", page([copy(1), copy(4)]));
  rig.word("m1", "handled").advance(5000);
  expect(messages(rig)).toEqual(["m1", "m2", "m4"]);
});

test("LO1: an unanswered refusal follows its id to the restored number, not the reused old number", () => {
  const rig = new Rig().start().answer("mail", page([copy(5)]));
  rig.word("m5", "never");
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), mailbox_id: "m2", newest: new Map([[session, 8n]]) },
    })
    .run();
  const before = rig.calls("refuse").length;
  rig.answer(
    "mail",
    page([copy(5, { message_id: "other" }), copy(8, { message_id: "m5" })], 8n, {
      mailbox_id: "m2",
    })
  );
  expect(messages(rig)).toEqual(["m5", "other"]);
  expect(rig.calls("refuse")).toHaveLength(before + 1);
  expect(rig.last("refuse").request).toMatchObject({
    verb: "refuse",
    request: { mailbox_id: "m2", seq: 8n, reason: { kind: "host_refused" } },
  });
});

test("HB1: a stationary handled place does not itself request mail", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3)]));
  for (let now = 90_000; now <= 3_600_000; now += 90_000) {
    rig
      .advance(now)
      .event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known(3n) })
      .run();
  }
  expect(rig.calls("mail")).toHaveLength(1);
});

test("HB6: at_host reports only copies actually given, never a buffered page end", () => {
  const rig = new Rig(2).start().answer("mail", page([copy(1), copy(2), copy(3), copy(4)]));
  expect(heartbeatMail(rig.state)).toEqual({ mailbox_id: "m1", at_host: new Map([[session, 2n]]) });
});

test("HB8: status distinguishes live delivery, pages, read reasons and movement", () => {
  const rig = idle();
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known(2n) })
    .run()
    .answer("mail", page([copy(1), copy(2)]));
  rig.word("m1", "handled").word("m2", "handled");
  ack(rig);
  ack(rig);
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(3) } }).run();
  expect(status(rig.state)).toMatchObject({
    live: 1,
    page: 2,
    reads: { "from-place": 1, reach: 1 },
    movedAt: 0,
    answered: { seq: 2n },
  });
});

test("EN4: close waits for the first page before sending the pending receipt", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.word("m1", "handled");
  reconnect(rig).event({ kind: "close", withinMs: 5000 }).run();
  expect(rig.calls("receipt")).toHaveLength(1);
  rig.answer("mail", page([copy(1)]));
  expect(rig.calls("receipt")).toHaveLength(2);
  ack(rig);
  expect(rig.acts.filter((act) => act.kind === "end-presence")).toHaveLength(1);
});

test("EN5: ending from inside give prevents every later buffered copy", () => {
  const rig = new Rig().start();
  const request = rig.last("mail");
  rig.event({
    kind: "answer",
    call: request.call,
    answer: {
      request_id: "x",
      result: page([copy(1), copy(2), copy(3), copy(4), copy(5), copy(6)]),
    },
  });
  while (rig.given().length === 0) rig.event({ kind: "time" });
  rig.event({ kind: "end", withinMs: 5000 }).word("m1", "handled");
  expect(messages(rig)).toEqual(["m1"]);
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
});

test("state text is canonical for maps and sets and contains no functions", () => {
  const state = newSession({ session, capabilities: [], options: { changes: [], isNew: false } });
  const a = { ...state, unfit: new Set(["mail", "list"] as const) };
  const b = { ...state, unfit: new Set(["list", "mail"] as const) };
  expect(textOf(a)).toBe(textOf(b));
  expect(textOf(state)).toContain('"bigint":"0"');
});

export { ack, currentReceipt, gap, giveGap, idle, messages, reconnect };
