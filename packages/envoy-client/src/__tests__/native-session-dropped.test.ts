import { expect, test } from "bun:test";
import { envelopeText } from "../../test/native/envelope-text";
import { gapIdOf } from "../../test/native/hex-id";
import {
  ack,
  copy,
  currentReceipt,
  gap,
  giveGap,
  known,
  messages,
  page,
  Rig,
  reconnect,
  session,
} from "../../test/native/session-bench";
import { heartbeatFence } from "../native/session";

const btw = (seq: number) =>
  copy(seq, {
    body: JSON.stringify({
      ...JSON.parse(envelopeText("mode")),
      payload: JSON.stringify({ delivery: { mode: "btw" } }),
    }),
  });

test("NF6: a copy that was given once and is refused by the host when it is read again holds up no later mail", () => {
  const rig = new Rig().start();
  rig.event({ kind: "capabilities", capabilities: ["btw"] });
  rig.answer("mail", page([btw(1)]));
  rig.word("m1", "not-now");
  reconnect(rig);
  rig.event({ kind: "capabilities", capabilities: [] });
  rig.answer("mail", page([btw(1), copy(2)], 2n));
  rig.advance(5_000).word("m1", "never");
  expect(messages(rig)).toEqual(["m1", "m1", "m2"]);
  rig.answer("refuse", { status: "refused" });
  ack(rig);
  rig.word("m2", "handled");
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(2n);
});

test("rule 2: a handled message is known again by the number that a discarded page showed", () => {
  const both = page([copy(1), copy(2)], 2n);
  const rig = new Rig().start().answer("mail", both);
  reconnect(rig).answer("mail", both);
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(4n) })
    .run();
  rig.word("m2", "not-now");
  rig.answer("mail", page([copy(4, { message_id: "m1" })], 4n));
  rig.word("m1", "handled");
  rig.answer("receipt", {
    mailbox_id: "m1",
    log_id: "l1",
    places: new Map([[session, { seq: 1n, log_seq: 10n, log_id: "l1" }]]),
  });
  rig.advance(5_000);
  rig.answer("mail", page([copy(2), copy(4, { message_id: "m1" })], 4n));
  rig.advance(10_000);
  expect(messages(rig)).toEqual(["m1", "m2", "m2"]);
});

test("rule 3: a copy that is put off again does not come from memory while the mailbox is read anew", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2)], 2n));
  reconnect(rig).answer("mail", page([copy(1), copy(2)], 2n));
  rig.word("m1", "not-now");
  rig.advance(5_000);
  rig.answer("mail", page([copy(1), copy(2)], 2n));
  const given = messages(rig).length;
  rig.word("m1", "not-now");
  rig.word("m2", "not-now");
  rig.advance(10_000);
  expect(messages(rig)).toHaveLength(given);
  rig.answer("mail", page([copy(1), copy(2)], 2n));
  expect(messages(rig).slice(given)).toEqual(["m1", "m2"]);
});

test("section 2: a read whose answer is lost keeps no finished message in memory once nothing asks for it", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)], 1n));
  rig.word("m1", "handled");
  rig.answer("receipt", {
    mailbox_id: "m1",
    log_id: "l1",
    places: new Map([[session, { seq: 1n, log_seq: 10n, log_id: "l1" }]]),
  });
  rig
    .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(2n) })
    .run();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(2) } }).run();
  rig.word("m2", "handled");
  rig.advance(120_000);
  rig.answer("receipt", {
    mailbox_id: "m1",
    log_id: "l1",
    places: new Map([[session, { seq: 2n, log_seq: 20n, log_id: "l1" }]]),
  });
  expect(rig.state.mailbox.identities.size).toBe(0);
  expect(rig.state.mailbox.passed).toEqual([{ seq: 2n, log_seq: 20n, log_id: "l1" }]);
});

test("rule 13: an empty mailbox confirms a gap after its log was restored under another name", () => {
  const empty = (log_id: string, gaps = page().gaps) => ({
    ...page([], 0n, { gaps }),
    log_id,
    through: new Map([[session, { seq: 0n, log_seq: 0n, log_id }]]),
  });
  const rig = new Rig().start().answer("mail", empty("l1"));
  ack(rig);
  reconnect(rig).answer("mail", empty("l2", [gap()]));
  giveGap(rig, "handled");
  expect(currentReceipt(rig)).toEqual(
    expect.objectContaining({
      gaps: [gapIdOf(gap())],
      places: new Map([[session, { seq: 0n, log_seq: 0n, log_id: "l2" }]]),
    })
  );
  expect(rig.acts.filter(({ kind }) => kind === "line")).toEqual([]);
});

test("LV7: a message that the host put off is given again from a page that moves to another mailbox", () => {
  const rig = new Rig().start();
  const first = rig.last("mail").call;
  expect(rig.last("mail").request).toEqual({ verb: "mail", request: { after: new Map() } });
  rig.advance(rig.now + 6_000);
  const second = rig.last("mail").call;
  expect(second).toBeGreaterThan(first);
  const copies = [copy(1), copy(2)];
  const other = { request_id: "x", result: page(copies, 2n, { mailbox_id: "m2" }) };
  rig
    .event({ kind: "answer", call: first, answer: { request_id: "x", result: page(copies) } })
    .run();
  rig.word("m2", "handled").event({ kind: "answer", call: second, answer: other }).run();
  expect(rig.last("mail").call).toBeGreaterThan(second);
  rig.word("m1", "not-now").answer("mail", other.result);
  rig.advance(rig.now + 6_000);
  expect(rig.state.mailbox.store).toBe("m2");
  expect(messages(rig)).toEqual(["m1", "m2", "m1"]);
});

const wayOverAnotherMailbox = (rig: Rig): Rig =>
  rig
    .event({
      kind: "live",
      own: true,
      live: { mailbox_id: "other", copy: copy(1, { message_id: "late" }) },
    })
    .run();

test("rule 3: a copy that the host has open holds back the place, also when the mailbox comes back over another one", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  wayOverAnotherMailbox(rig).answer("mail", page([], 1n));
  rig.advance(rig.now + 60_000);
  expect(rig.acts.filter(({ kind }) => kind === "line")).toEqual([]);
  expect(rig.calls("receipt")).toEqual([]);
  rig.word("m1", "handled");
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
});

test("rule 13: a refusal that ended with its mailbox holds back no place when that mailbox comes back", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page([btw(1)]))
    .word("m1", "never");
  expect(rig.calls("refuse")).toHaveLength(1);
  wayOverAnotherMailbox(rig).answer("mail", page([copy(2)], 2n));
  rig.word("m2", "handled");
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(2n);
  expect(rig.calls("refuse")).toHaveLength(1);
});

test("rule 13: a 'not now' holds the first read of a connection, but not once a mailbox that was left is named", () => {
  for (const isNamed of [false, true]) {
    const rig = new Rig().start().answer("mail", page());
    const other = { mailbox_id: "other" };
    wayOverAnotherMailbox(rig).answer("mail", page([copy(1)], 1n, other));
    if (isNamed)
      rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(2) } }).run();
    const before = rig.calls("mail").length;
    rig.event({ kind: "down" }).event({ kind: "up" }).word("m1", "not-now");
    expect(rig.calls("mail")).toHaveLength(isNamed ? before + 1 : before);
    rig.advance(rig.now + 4_000);
    expect(rig.calls("mail")).toHaveLength(isNamed ? before + 1 : before);
    if (!isNamed) rig.advance(rig.now + 1_000);
    expect(rig.calls("mail")).toHaveLength(before + 1);
  }
});
