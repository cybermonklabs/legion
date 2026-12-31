import { expect, test } from "bun:test";
import { gapIdOf } from "../../test/native/hex-id";
import {
  ack,
  answerTo,
  beat,
  comes,
  copy,
  currentReceipt,
  gap,
  giveGap,
  idle,
  known,
  messages,
  moves,
  page,
  Rig,
  reconnect,
  session,
} from "../../test/native/session-bench";
import { heartbeatMail, status } from "../native/session";

const lines = (rig: Rig) => rig.acts.filter(({ kind }) => kind === "line");
const silentSince = (rig: Rig) =>
  rig.acts.flatMap((act) =>
    act.kind === "tell" && act.notice.kind === "mail-silent" ? [act.notice.since] : []
  );
const none = (rest = {}) => page([], 0n, { through: new Map(), retry_after_ms: 1_000, ...rest });

const readsAfter = (after: ReadonlyMap<string, bigint>) =>
  expect.objectContaining({ request: expect.objectContaining({ after }) });
const namedAgain = (rig: Rig): Rig => comes(rig, copy(9, { message_id: "old" }), "m0");
const afterOther = (copies = [copy(1), copy(2)]): Rig => {
  const rig = new Rig().start().answer("mail", page([], 0n, { mailbox_id: "m0" }));
  comes(rig, copy(1), "m1").answer("mail", page(copies));
  expect(currentReceipt(rig).mailbox_id).toBe("m0");
  ack(rig);
  return rig;
};

test("rule 3: a page from the start that hides a copy which was put off moves no place past it", () => {
  const rig = afterOther().word("m2", "handled").word("m1", "not-now");
  namedAgain(rig).answer("mail", page([copy(2)]));
  rig.advance(5_000);
  expect(messages(rig)).toEqual(["m1", "m2", "m1"]);
  expect(lines(rig)).toEqual([]);
  expect(currentReceipt(rig)).toEqual(
    expect.objectContaining({ mailbox_id: "m1", places: new Map() })
  );
  ack(rig).word("m1", "handled");
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(2n);
});

test("rule 3: a page from the start that hides a refused copy moves no place past it", () => {
  const rig = afterOther().word("m1", "never");
  namedAgain(rig).answer("mail", page([copy(2)]));
  rig.word("m2", "handled");
  expect(lines(rig)).toEqual([]);
  expect(currentReceipt(rig).places).toEqual(new Map());
  ack(rig).answer("refuse", { status: "refused" });
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(2n);
});

test("LO1: a message whose refusal is out is refused by its new number once a page brings another mailbox", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page([copy(1)]))
    .word("m1", "never");
  moves(rig, page([copy(5, { message_id: "m1" })], 5n, { mailbox_id: "m2" }));
  expect(rig.last("refuse").request).toMatchObject({
    request: { mailbox_id: "m2", seq: 5n, reason: { kind: "host_refused" } },
  });
  expect(messages(rig)).toEqual(["m1"]);
});

test("HB6: a page of another mailbox starts at_host anew", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3)]));
  moves(rig, page([], 0n, { mailbox_id: "m2" }));
  expect(heartbeatMail(rig.state)).toEqual({});
  comes(rig, copy(1, { message_id: "n1" }), "m2");
  expect(heartbeatMail(rig.state)).toEqual({ mailbox_id: "m2", at_host: new Map([[session, 1n]]) });
});

test("HB7: a page that is dropped ends no standstill of the reads", () => {
  const rig = beat(idle(), known(5n));
  comes(rig.advance(4_000), copy(1, { message_id: "n1" }), "m2");
  rig.answer("mail", page([copy(1), copy(5)])).advance(119_999);
  expect(messages(rig)).toEqual([]);
  expect(silentSince(rig)).toEqual([]);
  rig.advance(120_000);
  expect(silentSince(rig)).toEqual([0]);
});

test("rule 9: a page that brings the gap ends the demand, also if its read went out before the heartbeat", () => {
  const rig = beat(idle(), known(1n));
  beat(rig, { ...known(1n), gaps: true });
  rig.answer("mail", page([copy(1)], 1n, { gaps: [gap()] }));
  const count = rig.calls("mail").length;
  giveGap(rig, "handled").word("m1", "handled");
  ack(rig).advance(60_000);
  expect(rig.calls("mail")).toHaveLength(count);
});

test("rule 3: a page of the present mailbox ends the pause of a put-off copy", () => {
  const rig = afterOther([copy(1)]);
  reconnect(rig).answer("mail", page([copy(1)]));
  namedAgain(rig.word("m1", "not-now"));
  rig.answer("mail", page([copy(2)], 2n, { more: true }));
  expect(messages(rig)).toEqual(["m1", "m2"]);
  expect(rig.last("mail").request).toEqual(readsAfter(new Map([[session, 2n]])));
});

test("rule 10: a page without the own mailbox brings no second receipt for the last handled message", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2)]));
  reconnect(rig).answer("mail", page([copy(1), copy(2)]));
  ack(rig.word("m1", "handled")).word("m2", "not-now");
  const count = rig.calls("receipt").length;
  rig.advance(5_000).answer("mail", none());
  expect(rig.calls("receipt")).toHaveLength(count);
});

test("LV12: a put-off copy of the mailbox before does not hold back the new one", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page([copy(41)], 41n))
    .word("m41", "not-now");
  const mail = copy(1, { message_id: "n1" });
  moves(rig, page([mail], 1n, { mailbox_id: "m2", more: true }));
  expect(messages(rig)).toEqual(["m41", "n1"]);
});

for (const [name, rest] of [
  ["says more", { more: true }],
  ["names a wait", { retry_after_ms: 1_000 }],
] as const)
  test(`HB7: what the host has put off stands since it was first given, also behind a page that ${name}`, () => {
    const both = [copy(1), copy(2)];
    const rig = new Rig().start().answer("mail", page(both));
    reconnect(rig).answer("mail", page(both));
    rig.word("m1", "not-now").word("m2", "not-now").advance(5_000);
    rig.answer("mail", page([copy(1)], 1n, rest)).word("m1", "handled");
    ack(rig)
      .advance(6_000)
      .answer("mail", page([copy(2)]));
    expect(messages(rig)).toEqual(["m1", "m2", "m1", "m2"]);
    expect(status(rig.state).oldestOpen).toBe(0);
    rig.advance(120_000);
    expect(silentSince(rig)).toEqual([0]);
  });

test("LO1: a receipt that is answered for another mailbox confirms nothing", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page([copy(1)]))
    .word("m1", "handled");
  const places = new Map([[session, { seq: 1n, log_seq: 10n, log_id: "l1" }]]);
  answerTo(rig, rig.last("receipt"), { result: { mailbox_id: "m2", log_id: "l1", places } });
  expect(status(rig.state)).toMatchObject({ answered: undefined, movedAt: undefined });
  expect(rig.last("mail").request).toEqual({ verb: "mail", request: { after: new Map() } });
  rig.answer("mail", page([copy(4, { message_id: "m1" })], 4n, { mailbox_id: "m2" }));
  expect(messages(rig)).toEqual(["m1"]);
  expect(currentReceipt(rig)).toMatchObject({ mailbox_id: "m2", handled: { message_id: "m1" } });
});

test("HB8: movedAt is when the place last rose, and an answer without the own place keeps it", () => {
  const rig = new Rig()
    .start()
    .advance(100)
    .answer("mail", page([copy(1)]));
  ack(rig.word("m1", "handled"));
  expect(status(rig.state)).toMatchObject({ movedAt: 100, answered: { seq: 1n } });
  for (const [now, places] of [
    [1_000, new Map([[session, { seq: 1n, log_seq: 10n, log_id: "l1" }]])],
    [2_000, new Map()],
  ] as const) {
    beat(rig.advance(now), { ...known(1n), gaps: true });
    rig.answer("mail", page([], 1n, { gaps: [gap(now)] }));
    giveGap(rig, "handled");
    const count = rig.calls("receipt").length;
    expect(currentReceipt(rig).gaps).toEqual([gapIdOf(gap(now))]);
    rig.answer("receipt", { mailbox_id: "m1", log_id: "l1", places }).advance(now + 500);
    expect(rig.calls("receipt")).toHaveLength(count);
    expect(status(rig.state)).toMatchObject({ movedAt: 100, answered: { seq: 1n } });
  }
});

test("RC4: a lower answer to an older try sends no receipt beside the newer one", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page([copy(1), copy(2)]))
    .word("m1", "handled");
  const older = rig.last("receipt");
  rig.advance(5_000).word("m2", "handled");
  const count = rig.calls("receipt").length;
  const places = new Map([[session, { seq: 0n, log_seq: 0n, log_id: "l1" }]]);
  answerTo(rig, older, { result: { mailbox_id: "m1", log_id: "l1", places } });
  expect(rig.calls("receipt")).toHaveLength(count);
});

test("rule 4: a place that would pass a copy which the host still has goes in no receipt, and the mailbox is read anew", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2)]));
  const { mailbox } = rig.state;
  const passed = mailbox.passed.filter(({ message_id }) => message_id !== "m1");
  rig.state = { ...rig.state, mailbox: { ...mailbox, passed } };
  rig.word("m2", "handled");
  expect(rig.calls("receipt")).toEqual([]);
  expect(lines(rig)).toEqual([{ kind: "line", what: "unsafe-receipt", since: 0 }]);
  expect(rig.calls("mail")).toHaveLength(1);
  rig.advance(5_000);
  expect(rig.last("mail").request).toEqual(readsAfter(new Map()));
  rig.answer("mail", page([copy(1)], 2n)).advance(15_000);
  expect(rig.calls("mail")).toHaveLength(2);
  expect(lines(rig)).toHaveLength(2);
  expect(currentReceipt(rig).places).toEqual(new Map());
  expect(currentReceipt(rig).handled?.message_id).toBe("m2");
  ack(rig).word("m1", "handled");
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(2n);
  expect(messages(rig)).toEqual(["m1", "m2"]);
});
