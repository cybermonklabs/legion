import { expect, test } from "bun:test";
import {
  ack,
  beat,
  comes,
  copy,
  gap,
  idle,
  known,
  messages,
  page,
  type Rig,
  reconnect,
  STORED,
  saveAll,
} from "../../test/native/session-bench";

const inMode = (seq: number, mode: string) => {
  const one = copy(seq);
  const text = "body" in one ? one.body : "{}";
  const body = { ...JSON.parse(text), payload: JSON.stringify({ delivery: { mode } }) };
  return copy(seq, { body: JSON.stringify(body) });
};
const takes = (rig: Rig, ...capabilities: string[]) =>
  rig.event({ kind: "capabilities", capabilities }).run();
const isOut = (rig: Rig, kind: string): boolean =>
  rig.state.attempts.some((attempt) => attempt.kind === kind);

test("rule 2: a put-off message whose next page did not show it is given when it comes live", () => {
  const rig = beat(idle(), known(1n)).answer("mail", page([copy(1)]));
  rig.word("m1", "not-now");
  beat(rig, { ...known(), mailbox_id: "m2" }).answer("mail", page());
  if (isOut(rig, "receipt")) ack(rig);
  comes(rig, copy(1));
  comes(rig, copy(2));
  for (let now = 30_000; now <= 120_000; now += 30_000) {
    beat(rig.advance(now), known(2n));
    while (isOut(rig, "mail")) rig.answer("mail", page([copy(1), copy(2)]));
  }
  expect(messages(rig)).toEqual(["m1", "m1", "m2"]);
});

test("rule 2: a put-off message that comes live keeps its five seconds, in one mailbox and after a word on another", () => {
  for (const isMoved of [false, true])
    for (const at of [100, 3_000, 4_900]) {
      const rig = beat(idle(), known(1n)).answer("mail", page([copy(1)]));
      rig.word("m1", "not-now");
      if (isMoved) beat(rig, { ...known(), mailbox_id: "m2" }).answer("mail", page());
      comes(rig.advance(at), copy(1));
      while (isOut(rig, "mail")) rig.answer("mail", page([copy(1)]));
      expect(messages(rig.advance(4_999))).toEqual(["m1"]);
      rig.advance(5_000);
      while (isOut(rig, "mail")) rig.answer("mail", page([copy(1)]));
      expect(messages(rig)).toEqual(["m1", "m1"]);
    }
});

test.each(["not-now", "failure"] as const)(
  "rule 8: a message whose mode the host has stopped taking is refused and not given again, after %s",
  (what) => {
    const rig = takes(idle(), "steer", "btw");
    comes(rig, inMode(1, "steer"));
    takes(rig, "btw");
    if (what === "not-now") rig.word("m1", what);
    else {
      const call = rig.given().length;
      rig.event({ kind: "failure", call, error: new Error("the host fails") }).run();
    }
    rig.advance(5_000);
    expect(messages(rig)).toEqual(["m1"]);
    expect(rig.calls("refuse")[0]?.request.request).toMatchObject({
      mailbox_id: "m1",
      seq: 1n,
      reason: { kind: "host_refused" },
    });
  }
);

test("rule 8: a message whose mode the host still takes comes again after its five seconds", () => {
  const rig = takes(idle(), "steer", "btw");
  comes(rig, inMode(1, "btw"));
  takes(rig, "btw").word("m1", "not-now");
  expect(messages(rig.advance(4_999))).toEqual(["m1"]);
  expect(messages(rig.advance(5_000))).toEqual(["m1", "m1"]);
});

test("rule 9: a page's gap comes before each copy of that page, also beside an open one with a higher number", () => {
  const rig = beat(idle(), known(2n)).answer("mail", page([copy(2)]));
  rig.event({ kind: "rights" }).event({ kind: "up" }).run().answer("list", STORED);
  saveAll(rig);
  rig.answer("mail", page([copy(1), copy(2), copy(3)], 3n, { gaps: [gap()] }));
  const given = rig
    .given()
    .map(({ item }) => (item.kind === "message" ? item.mail.message_id : item.kind));
  expect(given).toEqual(["m2", "gap", "m1", "m3"]);
});

test("rule 9: two gaps of a page keep their order before its copies", () => {
  const rig = beat(idle(), known(2n)).answer("mail", page([copy(2)]));
  reconnect(rig).answer("mail", page([copy(1), copy(2)], 2n, { gaps: [gap(10), gap(20)] }));
  const since = rig
    .given()
    .map(({ item }): string | number => (item.kind === "gap" ? item.gap.since : item.kind));
  expect(since).toEqual(["message", 10, 20, "message"]);
});
