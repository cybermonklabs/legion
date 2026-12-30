import { expect, test } from "bun:test";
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
  list,
  messages,
  page,
  Rig,
  reconnect,
  STORED,
  saveAll,
  saves,
  session,
} from "../../test/native/session-bench";
import { hasEnded } from "../native/session";

const close = (rig: Rig, withinMs = 10_000) => rig.event({ kind: "close", withinMs }).run();
const end = (rig: Rig, withinMs = 10_000) => rig.event({ kind: "end", withinMs }).run();
const presences = (rig: Rig) => rig.acts.filter(({ kind }) => kind === "end-presence").length;
const ends = (rig: Rig) =>
  rig.calls("list").filter(({ request }) => "end" in request.request).length;
const follow = (rig: Rig, topic: string) =>
  rig.event({ kind: "changes", changes: [{ id: topic, topic, kind: "follow" }] }).run();
const calls = (rig: Rig) => rig.acts.filter(({ kind }) => kind === "call").length;

test("rule 14: a program that stops sends no change of its list, also while a receipt is out", () => {
  const rig = close(comes(idle(), copy(1)).word("m1", "handled"));
  const count = rig.calls("list").length;
  follow(rig, "T").advance(5_000);
  expect(rig.calls("receipt").length).toBeGreaterThan(1);
  expect(rig.calls("list")).toHaveLength(count);
});

test("rule 14: a program that stops signs in and reads only once a receipt needs it", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  close(rig.event({ kind: "rights" }).event({ kind: "up" }));
  rig.advance(1_000);
  expect([rig.calls("list").length, rig.calls("mail").length]).toEqual([1, 1]);
  rig.word("m1", "handled");
  expect(rig.calls("list")).toHaveLength(2);
  rig.answer("list", STORED);
  expect(rig.calls("mail")).toHaveLength(2);
  rig.answer("mail", page([copy(1)]));
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);

  const other = new Rig().start().answer("mail", page([copy(1)]));
  close(reconnect(other.event({ kind: "down" }).event({ kind: "close", withinMs: 10_000 })));
  expect(other.calls("mail")).toHaveLength(1);
  other.word("m1", "handled");
  expect(other.calls("mail")).toHaveLength(2);
});

test("rule 6: a program that stops sends the list that is due before the refusal that asks for it", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  beat(close(rig), { ...known(1n), log_id: "l2" });
  const count = rig.acts.length;
  rig.word("m1", "never");
  const verbs = rig.acts
    .slice(count)
    .flatMap((act) => (act.kind === "call" ? [act.request.verb] : []));
  expect(verbs).toEqual(["list", "refuse"]);
});

test("rule 14: a program that stops reads no new mail, also while a receipt is out", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2)]));
  beat(close(rig.word("m1", "handled")), known(5n));
  expect(rig.calls("mail")).toHaveLength(1);
  ack(rig);
  beat(rig, known(6n));
  expect(rig.calls("mail")).toHaveLength(1);
});

test("EN4: close waits before the first page for the place of a refused message and for a saved gap", () => {
  const refused = new Rig()
    .start()
    .answer("mail", page([copy(1)]))
    .word("m1", "never");
  refused.answer("refuse", { status: "refused" });
  const saved = new Rig().start().answer("mail", page([], 0n, { gaps: [gap()] }));
  giveGap(saved, "handled");
  for (const rig of [refused, saved]) {
    close(reconnect(rig));
    expect(presences(rig)).toBe(0);
    rig.answer("mail", page(rig === refused ? [copy(1)] : []));
    ack(rig);
    expect(presences(rig)).toBe(1);
    expect(rig.now).toBe(0);
  }
  expect(currentReceipt(refused).places.get(session)?.seq).toBe(1n);
  expect(currentReceipt(saved).gaps).toEqual([gap()]);
});

test.each([
  ["a stop", close],
  ["an end for good", end],
])(
  "rule 14: %s does not wait for the first page where the wait of an older page outlasts the bound",
  (_, stops) => {
    const waitsFor = (retry_after_ms: number) => {
      const rig = new Rig().start().answer("mail", page([copy(1)], 1n, { retry_after_ms }));
      return stops(reconnect(rig.word("m1", "handled")));
    };
    expect(presences(waitsFor(60_000))).toBe(1);
    const short = waitsFor(5_000);
    expect(presences(short)).toBe(0);
    ack(short.advance(6_500).answer("mail", page([copy(1)])));
    expect(presences(short)).toBe(1);
  }
);

test("EN1: close waits for no message that the host put off, and for nothing that is confirmed", () => {
  const putOff = new Rig().start().answer("mail", page([copy(1)]));
  close(reconnect(putOff)).word("m1", "not-now");
  expect(presences(putOff)).toBe(1);

  const confirmed = comes(idle(), copy(1)).word("m1", "handled");
  ack(beat(confirmed, known(2n)));
  expect(confirmed.calls("mail")).toHaveLength(2);
  expect(presences(close(confirmed))).toBe(1);
});

test("EN1: close waits for no second try of a receipt once the first one is answered", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page([copy(1)]))
    .word("m1", "handled");
  const older = rig.last("receipt");
  rig.advance(5_000);
  expect(rig.calls("receipt")).toHaveLength(2);
  answerTo(rig, older, {
    result: { mailbox_id: "m1", log_id: "l1", places: currentReceipt(rig).places },
  });
  expect(presences(close(rig))).toBe(1);
});

test("EN1: close waits for no sign-in that is out", () => {
  const rig = new Rig().event({ kind: "up" }).run();
  expect(rig.calls("list")).toHaveLength(1);
  expect(presences(close(rig))).toBe(1);
});

test("EN4: an end for good waits for the first page too, while a receipt can still go", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page([copy(1)]))
    .word("m1", "handled");
  end(reconnect(rig));
  expect([presences(rig), ends(rig)]).toEqual([0, 0]);
  ack(rig.answer("mail", page([copy(1)])));
  expect([presences(rig), ends(rig)]).toEqual([1, 1]);
});

test("EN3: an end for good without any list is over once the presence has ended", () => {
  const rig = end(new Rig().event({ kind: "up" }).run()).advance(8_000);
  expect([presences(rig), ends(rig)]).toEqual([1, 0]);
  expect(hasEnded(rig.state, rig.now)).toBe(false);
  rig.event({ kind: "presence-ended" }).run();
  expect(hasEnded(rig.state, rig.now)).toBe(true);
});

test("EN3: an end for good is not over before its list end is answered, though the presence has ended", () => {
  const rig = end(idle()).event({ kind: "presence-ended" }).run();
  expect(ends(rig)).toBe(1);
  expect(hasEnded(rig.state, rig.now)).toBe(false);
  rig.answer("list", { status: "ended" });
  expect(hasEnded(rig.state, rig.now)).toBe(true);
});

test("rule 14: once the presence ends, no receipt and no save goes, and after the bound nothing at all", () => {
  const rig = comes(idle(), copy(1)).word("m1", "handled");
  saveAll(rig);
  end(rig, 20_000).advance(18_000);
  expect(presences(rig)).toBe(1);
  const count = { receipt: rig.calls("receipt").length, save: saves(rig).length };
  rig.advance(19_750);
  expect(rig.calls("receipt")).toHaveLength(count.receipt);
  rig.now = 20_000;
  const all = rig.acts.length;
  follow(rig, "T");
  rig.answer("list", { status: "ended" }).advance(60_000);
  expect(rig.acts).toHaveLength(all);
  expect(rig.at).toBeUndefined();

  const early = follow(new Rig().start(), "T");
  close(early, 1_000).now = 1_000;
  early.answer("list", { ...STORED, list: { ...list, list_seq: 2n, topics: ["T"] } });
  const written = early.acts.length;
  early.event({ kind: "saved", id: saves(early).at(-1)?.id ?? 0 }).run();
  expect(early.acts).toHaveLength(written);
});

test("rule 14: once the presence ends, no receipt and no refusal goes again", () => {
  for (const stop of [close, end]) {
    const rig = comes(comes(idle(), copy(1)), copy(2))
      .word("m1", "handled")
      .word("m2", "never");
    const count = rig.calls("receipt").length;
    stop(rig, 6_000).advance(4_000);
    expect(presences(rig)).toBe(1);
    rig.advance(5_000);
    expect(rig.calls("receipt")).toHaveLength(count);
    expect(rig.calls("refuse")).toHaveLength(1);
  }
});

test("rule 14: a second close leaves the list in force", () => {
  const rig = close(close(idle()));
  expect([presences(rig), ends(rig)]).toEqual([1, 0]);
});

test("rule 14: a stop has its alarms at the share of the presence and at the bound, and none once it is over", () => {
  const rig = close(new Rig().start().answer("mail", page([copy(1)])));
  expect(rig.at).toBe(8_000);
  rig.advance(8_000);
  expect([presences(rig), rig.at]).toEqual([1, 10_000]);
  rig.event({ kind: "presence-ended" }).run();
  expect(rig.at).toBeUndefined();
});

test("rule 14: a second word can only shorten a stop and turn it into an end for good", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  end(rig, 60_000);
  close(rig, 10_000).advance(7_999);
  expect([presences(rig), ends(rig)]).toEqual([0, 0]);
  rig.advance(8_000);
  expect([presences(rig), ends(rig)]).toEqual([1, 1]);
  rig.answer("list", { status: "ended" }).event({ kind: "presence-ended" }).run();
  expect(hasEnded(rig.state, rig.now)).toBe(true);
  for (const kind of ["close", "end"] as const) {
    const count = calls(rig);
    rig.event({ kind, withinMs: 60_000 }).run();
    expect(hasEnded(rig.state, rig.now)).toBe(true);
    expect(calls(rig)).toBe(count);
  }
});

test("rule 14: a second word to stop does not call an open list end answered", () => {
  const rig = end(idle()).event({ kind: "presence-ended" }).run();
  close(rig);
  expect(hasEnded(rig.state, rig.now)).toBe(false);
  rig.answer("list", { status: "ended" });
  expect(hasEnded(rig.state, rig.now)).toBe(true);
});

test("EN5: a copy that comes live after the host's word to stop is not given", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  comes(close(rig), copy(2));
  expect(messages(rig)).toEqual(["m1"]);
  answerTo(rig.word("m1", "handled"), rig.last("receipt"), {
    result: { mailbox_id: "m1", log_id: "l1", places: currentReceipt(rig).places },
  });
  expect(presences(rig)).toBe(1);
});

test.each([
  ["a stop", close],
  ["an end for good", end],
])(
  "rule 14: %s does not wait for the first page where the wait of an older page outlasts the bound",
  (_, stops) => {
    const waitsFor = (retry_after_ms: number) => {
      const rig = new Rig().start().answer("mail", page([copy(1)], 1n, { retry_after_ms }));
      return stops(reconnect(rig.word("m1", "handled")));
    };
    expect(presences(waitsFor(60_000))).toBe(1);
    const short = waitsFor(5_000);
    expect(presences(short)).toBe(0);
    ack(short.advance(6_500).answer("mail", page([copy(1)])));
    expect(presences(short)).toBe(1);
  }
);
