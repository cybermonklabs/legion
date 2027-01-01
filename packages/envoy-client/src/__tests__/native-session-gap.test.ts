import { expect, test } from "bun:test";
import { gapIdOf } from "../../test/native/hex-id";
import {
  ack,
  beat,
  copy,
  currentReceipt,
  gap,
  giveGap,
  idle,
  known,
  messages,
  page,
  Rig,
  reconnect,
  session,
} from "../../test/native/session-bench";
import { heartbeatFence } from "../native/session";

test("GP1: gap heartbeats coalesce while held and stale pre-receipt gap answers count for nothing", () => {
  const rig = idle();
  const mail = { ...known(), gaps: true };
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail })
    .run()
    .answer("mail", page([], 0n, { gaps: [gap()] }));
  expect(rig.given().filter((act) => act.item.kind === "gap")).toHaveLength(1);
  const fence = heartbeatFence(rig.state, rig.now);
  for (let now = 90_000; now <= 600_000; now += 90_000)
    rig.advance(now).event({ kind: "heartbeat", fence, mail }).run();
  rig.advance(600_000);
  expect(rig.calls("mail")).toHaveLength(2);
  giveGap(rig, "handled");
  expect(currentReceipt(rig).gaps).toEqual([gapIdOf(gap())]);
  ack(rig);
  expect(currentReceipt(rig).handled).toBeNull();
  expect(currentReceipt(rig).places.get(session)).toEqual({ seq: 0n, log_seq: 0n, log_id: "l1" });
  rig.event({ kind: "heartbeat", fence, mail }).run();
  expect(rig.calls("mail")).toHaveLength(2);
});

test("GP2: a gap with an open start reaches the host as it came, and its receipt has no such word", () => {
  const rig = idle();
  const mail = { ...known(), gaps: true };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
  rig.answer("mail", page([], 0n, { gaps: [{ ...gap(), open_start: true }] }));
  expect(rig.given().at(-1)?.item).toEqual({ kind: "gap", gap: { ...gap(), open_start: true } });
  giveGap(rig, "handled");
  expect(currentReceipt(rig).gaps).toEqual([gapIdOf(gap())]);
  expect(currentReceipt(rig).gaps[0]).not.toHaveProperty("open_start");
});

test("GP1: a heartbeat before the first page does not make its read stale", () => {
  const rig = new Rig().start();
  const first = rig.last("mail");
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(1n) })
    .run();
  rig
    .event({
      kind: "answer",
      call: first.call,
      answer: { request_id: "first", result: page([copy(1)]) },
    })
    .run();
  expect(messages(rig)).toEqual(["m1"]);
  expect(rig.calls("mail")).toHaveLength(1);
});

test("GP1: a gap heartbeat after a read was sent requires a later read", () => {
  const rig = idle();
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(1n) })
    .run();
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(1n), gaps: true },
    })
    .run();
  rig.answer("mail", page([copy(1)]));
  rig.word("m1", "handled");
  expect(rig.calls("mail")).toHaveLength(3);
  rig.answer("mail", page([], 1n, { gaps: [gap()] }));
  expect(rig.given().filter((act) => act.kind === "give" && act.item.kind === "gap")).toHaveLength(
    1
  );
});

test("GP1: an unseen store loss does not delay a valid live copy before its gap heartbeat", () => {
  const rig = idle();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  expect(messages(rig)).toEqual(["m1"]);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(1n), gaps: true },
    })
    .run();
  rig.answer("mail", page([], 1n, { gaps: [gap()] }));
  expect(rig.given().map((act) => (act.kind === "give" ? act.item.kind : ""))).toEqual([
    "message",
    "gap",
  ]);
});

test("GP1: one gap-only receipt restores every standing mailbox place", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.word("m1", "handled");
  ack(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(1n), gaps: true },
    })
    .run();
  rig.answer("mail", page([], 1n, { gaps: [gap()] }));
  giveGap(rig, "handled");
  expect(currentReceipt(rig).places.get(session)).toEqual({ seq: 1n, log_seq: 10n, log_id: "l1" });
  expect(currentReceipt(rig).gaps).toEqual([gapIdOf(gap())]);
  ack(rig);
  expect(rig.state.mailbox.answered?.seq).toBe(1n);
  expect(messages(rig)).toEqual(["m1"]);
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

test("GP2: a gap added beside older open calls returns without waiting for those calls", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  reconnect(rig).answer("mail", page([], 1n, { gaps: [gap()] }));
  giveGap(rig, "not-now");
  rig.advance(5000);
  expect(rig.given().filter((act) => act.kind === "give" && act.item.kind === "gap")).toHaveLength(
    2
  );
  expect(messages(rig)).toEqual(["m1"]);
});

test("GP2: a gap waits for a free one of sixteen slots, before new page copies", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page(Array.from({ length: 16 }, (_, n) => copy(n + 1))));
  reconnect(rig).answer("mail", page([copy(17), copy(18), copy(19)], 19n, { gaps: [gap()] }));
  expect(rig.given()).toHaveLength(16);
  rig.word("m1", "handled");
  expect(rig.given().at(-1)).toMatchObject({ item: { kind: "gap" } });
  giveGap(rig, "not-now");
  rig.advance(5000);
  expect(rig.given().at(-1)).toMatchObject({ item: { kind: "gap" } });
  giveGap(rig, "never");
  rig.advance(10_000);
  expect(rig.given().at(-1)).toMatchObject({ item: { kind: "gap" } });
  expect(messages(rig)).not.toContain("m17");
  giveGap(rig, "handled");
  expect(currentReceipt(rig).gaps).toEqual([]);
  ack(rig);
  expect(currentReceipt(rig).gaps).toEqual([gapIdOf(gap())]);
});

test("GP2: a restored page's gap precedes new mail without constraining a revived put-off copy", () => {
  const rig = new Rig().start().answer("mail", page([copy(2), copy(3)]));
  rig.word("m2", "not-now");
  rig.word("m3", "handled");
  const receipt = rig.last("receipt");
  rig
    .event({
      kind: "answer",
      call: receipt.call,
      answer: { request_id: "old", refusal: { code: "other_mailbox", mailbox_id: "m2" } },
    })
    .run();
  const before = rig.given().length;
  rig.answer(
    "mail",
    page([copy(2), copy(4)], 4n, { mailbox_id: "m2", gaps: [{ ...gap(), mailbox_id: "m2" }] })
  );
  rig.advance(5000);
  const given = rig.given().slice(before);
  const gapAt = given.findIndex((act) => act.item.kind === "gap");
  const newAt = given.findIndex(
    (act) => act.item.kind === "message" && act.item.mail.message_id === "m4"
  );
  expect(gapAt).toBeGreaterThanOrEqual(0);
  expect(newAt).toBeGreaterThan(gapAt);
  expect(messages(rig).filter((id) => id === "m2")).toHaveLength(2);
});

test("GP3: successive unnumbered losses are distinguished by their since", () => {
  const rig = new Rig().start().answer("mail", page([], 0n, { gaps: [gap(10)] }));
  giveGap(rig, "handled");
  ack(rig);
  ack(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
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

for (const isLater of [false, true]) {
  test(`GP1: a confirmed gap in the page of a read asked for ${isLater ? "later" : "before"} is not given again, and one more receipt names it`, () => {
    const rig = idle();
    const mail = { ...known(), gaps: true };
    rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
    const first = rig.last("mail").call;
    rig.advance(rig.now + 5_000);
    const second = rig.last("mail").call;
    const answer = (call: number, gaps = [gap()]) => {
      const result = page([], 0n, { gaps });
      rig.event({ kind: "answer", call, answer: { request_id: `${call}`, result } }).run();
    };
    answer(first);
    giveGap(rig, "handled");
    if (isLater) answer(second, []);
    ack(rig);
    const given = rig.given().length;
    const receipts = rig.calls("receipt").length;
    if (isLater) {
      rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
      rig.advance(rig.now + 60_000);
    }
    const asked = rig.last("mail").call;
    expect(asked > second).toBe(isLater);
    answer(asked);
    expect(rig.given()).toHaveLength(given);
    expect(rig.calls("receipt")).toHaveLength(receipts + 1);
    expect(currentReceipt(rig).gaps).toEqual([gapIdOf(gap())]);
  });
}

test("GP4: an unsaved gap alone is delivered after a new program starts", () => {
  const first = new Rig().start().answer("mail", page([], 0n, { gaps: [gap()] }));
  expect(first.state.mailbox.savedGaps).toEqual([]);
  const second = new Rig().start().answer("mail", page([], 0n, { gaps: [gap()] }));
  expect(second.given()[0]).toMatchObject({ item: { kind: "gap", gap: gap() } });
  giveGap(second, "handled");
  ack(second);
  ack(second);
  reconnect(second).answer("mail", page([], 0n));
  expect(
    second.given().filter((act) => act.kind === "give" && act.item.kind === "gap")
  ).toHaveLength(1);
});

for (const broken of [false, true]) {
  test(`GP5: a joined gap remains new ${broken ? "across a break" : "on the same connection"} after the original is saved`, () => {
    const old = gap(10);
    const joined = { ...gap(9), last_lost: 20n };
    const rig = new Rig().start().answer("mail", page([], 0n, { gaps: [old] }));
    ack(rig);
    giveGap(rig, "handled");
    if (broken) reconnect(rig).answer("mail", page([], 20n, { gaps: [joined] }));
    else {
      ack(rig);
      rig
        .event({
          kind: "heartbeat",
          fence: heartbeatFence(rig.state, rig.now),
          mail: { ...known(20n), gaps: true },
        })
        .run();
      rig.answer("mail", page([], 20n, { gaps: [joined] }));
    }
    expect(
      rig
        .given()
        .flatMap((act) =>
          act.kind === "give" && act.item.kind === "gap" ? [act.item.gap.since] : []
        )
    ).toEqual([10, 9]);
    giveGap(rig, "handled");
    if (rig.state.attempts.some(({ kind }) => kind === "receipt")) ack(rig);
    const receipt = currentReceipt(rig);
    expect(receipt.gaps).toContainEqual(gapIdOf(joined));
    expect(receipt.gaps.some(({ gap_id }) => gap_id === old.gap_id)).toBe(false);
  });
}

test("GP6: a future gap kind is shown unchanged ahead of the page's messages", () => {
  const value = { ...gap(), kind: "future_gap" };
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2)], 2n, { gaps: [value] }));
  expect(rig.given().map((act) => (act.kind === "give" ? act.item.kind : ""))).toEqual([
    "gap",
    "message",
    "message",
  ]);
  giveGap(rig, "handled");
  expect(currentReceipt(rig).gaps).toEqual([gapIdOf(value)]);
});

test("rule 9: a gap that was put off comes again after its five seconds, though a new connection has dropped the copy before it", () => {
  const rig = new Rig().start().answer("mail", page([copy(3)], 3n));
  beat(rig, { ...known(3n), gaps: true }).answer("mail", page([], 3n, { gaps: [gap()] }));
  rig.word("m3", "not-now");
  giveGap(rig, "not-now");
  reconnect(rig).answer("mail", page([], 2n, { gaps: [gap()], more: true }));
  const gaps = () => rig.given().filter(({ item }) => item.kind === "gap").length;
  expect(rig.last("mail").request).toMatchObject({ request: { reach: 3n } });
  rig.advance(4_999);
  expect(gaps()).toBe(1);
  rig.advance(5_000);
  expect(gaps()).toBe(2);
});

test("GP11 and rule 9: so it does where the copies around it are put off and have to be read again", () => {
  const rig = new Rig().start().answer("mail", page([copy(5)]));
  reconnect(rig).answer("mail", page([copy(3), copy(5)], 5n, { gaps: [gap()] }));
  rig.word("m3", "not-now");
  giveGap(rig, "not-now");
  rig.word("m5", "not-now");
  const gaps = () => rig.given().filter(({ item }) => item.kind === "gap").length;
  expect(gaps()).toBe(1);
  rig.advance(5_000);
  expect(rig.last("mail").request).toMatchObject({ request: { after: new Map() } });
  expect(gaps()).toBe(2);
});

test("rule 9: a gap that is put off after the copy before it has to be read again comes after its own five seconds", () => {
  const rig = new Rig().start().answer("mail", page([copy(3)]));
  reconnect(rig).answer("mail", page([copy(3)], 3n, { gaps: [gap()] }));
  rig.word("m3", "not-now").advance(1_000);
  giveGap(rig, "not-now");
  const gaps = () => rig.given().filter(({ item }) => item.kind === "gap").length;
  rig.advance(5_999);
  expect(gaps()).toBe(1);
  rig.advance(6_000);
  expect(gaps()).toBe(2);
});

test("rule 9: a gap that was put off keeps its own five seconds beside a copy that was put off later and comes in by a page", () => {
  const rig = new Rig().start().answer("mail", page([copy(3), copy(4)]));
  beat(rig, { ...known(4n), gaps: true }).answer("mail", page([], 4n, { gaps: [gap()] }));
  giveGap(rig.advance(100), "not-now");
  beat(rig, { ...known(), mailbox_id: "m2" }).answer("mail", page([], 0n, { mailbox_id: "m2" }));
  rig.advance(200).word("m3", "not-now");
  beat(rig, known(4n))
    .answer("mail", page([copy(3), copy(4)]))
    .word("m4", "handled");
  const gaps = () => rig.given().filter(({ item }) => item.kind === "gap").length;
  rig.advance(5_099);
  expect(gaps()).toBe(1);
  rig.advance(5_100);
  expect(gaps()).toBe(2);
});

test("rule 9: a page's new gap goes at once, though the one before it is open at the host behind a copy that was put off", () => {
  const rig = new Rig().start().answer("mail", page([copy(2)]));
  beat(rig, { ...known(2n), gaps: true }).answer("mail", page([], 2n, { gaps: [gap(10)] }));
  rig.word("m2", "not-now");
  reconnect(rig).answer("mail", page([copy(2)], 2n, { gaps: [gap(10), gap(20)] }));
  const gaps = rig.given().flatMap(({ item }) => (item.kind === "gap" ? [item.gap.since] : []));
  expect(gaps).toEqual([10, 20]);
});

test("rule 9: a gap that waits behind a full row goes at once when the host puts off a message before it that comes again from memory", () => {
  const first = Array.from({ length: 15 }, (_, n) => copy(n + 1));
  const rig = new Rig().start().answer("mail", page(first, 15n, { more: true }));
  rig.answer("mail", page([copy(16)], 16n, { gaps: [gap(20), gap(21)] }));
  const gaps = () => rig.given().flatMap(({ item }) => (item.kind === "gap" ? [item.gap] : []));
  expect(gaps()).toEqual([gap(20)]);
  rig.word("m2", "not-now");
  expect(gaps()).toEqual([gap(20), gap(21)]);
  expect(rig.calls("mail")).toHaveLength(2);
});
