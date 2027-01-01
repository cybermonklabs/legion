import { describe, expect, test } from "bun:test";
import type {
  SessionGivenCopy,
  SessionGivenId,
  SessionMailCopy,
} from "@legion/contracts/envoy-native";
import { envelopeText } from "../../test/native/envelope-text";
import {
  A,
  after,
  afterOf,
  handlesAll,
  mailOf,
  names,
  pageOf,
  reads,
  shown,
  some,
} from "../../test/native/replaced-bench";
import {
  ack,
  answerTo,
  beat,
  comes,
  copy,
  currentReceipt,
  idle,
  known,
  messages,
  page,
  type Rig,
  reconnect,
  session,
  zero,
} from "../../test/native/session-bench";
import {
  finishedGiven,
  finishGiven,
  leaveGiven,
  NONE_GIVEN,
  nextGiven,
  takeGiven,
} from "../native/given-again";
import type { HostWord } from "../native/host";

const G = 1_000;

const again = (
  seq: number,
  given_at = G,
  change: Partial<SessionMailCopy> = {}
): SessionGivenCopy => ({ ...copy(seq, change), given_at }) as SessionGivenCopy;

const stretch = (from: number, to: number, given_at = G): readonly SessionGivenCopy[] =>
  Array.from({ length: to - from + 1 }, (_, n) => again(from + n, given_at));

/** An idle session whose place is 50, above all that is given again. */
function handled50(limit?: number): Rig {
  const rig = idle(limit);
  comes(rig, copy(50, { before: 0n }));
  ack(rig.word("m50", "handled"));
  rig.acts.length = 0;
  return rig;
}

const empty = (given_again: readonly SessionGivenCopy[] = [], through = 50n) =>
  page([], through, { given_again });

/** The flag of a heartbeat, and the page of the read that it starts. */
const flag = (rig: Rig, newest = 50n): Rig => beat(rig, { ...known(newest), given_again: true });
const brings = (rig: Rig, given_again: readonly SessionGivenCopy[]): Rig =>
  flag(rig).answer("mail", empty(given_again));

/** What the host was given again, as the message and its time. */
const given = (rig: Rig) =>
  rig
    .given()
    .flatMap(({ item }) =>
      item.kind === "message" && item.givenAgain ? [`${item.mail.message_id} ${item.givenAt}`] : []
    );

/** The host's word on the newest gift of this message at this time. */
function says(rig: Rig, seq: number, word: HostWord, given_at = G): Rig {
  const act = rig
    .given()
    .filter(
      ({ item }) =>
        item.kind === "message" && item.mail.message_id === `m${seq}` && item.givenAt === given_at
    )
    .at(-1);
  if (act === undefined) throw new Error(`m${seq} is not given again`);
  return rig.event({ kind: "word", call: act.call, word }).run();
}

const named = (rig: Rig): readonly SessionGivenId[] =>
  rig
    .calls("receipt")
    .flatMap(({ request }) => (request.verb === "receipt" ? request.request.given_again : []));

const one = (seq: number, given_at = G): SessionGivenId => ({
  given_at,
  session,
  seq: BigInt(seq),
});

describe("mail given again", () => {
  test("RC10: three known messages come again once calls are free, each once, and no place moves", () => {
    const rig = flag(handled50());
    for (let n = 51; n <= 66; n++) comes(rig, copy(n));
    rig.answer("mail", empty(stretch(1, 3)));
    expect(given(rig)).toEqual([]);
    rig.word("m66", "handled").word("m65", "handled");
    expect(given(rig)).toEqual([`m1 ${G}`, `m2 ${G}`]);
    rig.word("m64", "handled");
    for (const seq of [3, 2, 1]) says(rig, seq, "handled");
    ack(rig);
    expect(named(rig).at(-1)).toEqual(one(3));
    rig.answer("mail", empty(stretch(1, 3), 66n));
    expect(given(rig)).toEqual([`m1 ${G}`, `m2 ${G}`, `m3 ${G}`]);
    expect([...currentReceipt(rig).places.values()].every(({ seq }) => seq === 50n)).toBe(true);
    expect(rig.calls("refuse")).toEqual([]);
  });

  test("RC11: the page of a read from before the receipt does not show a message again, nor name it in a receipt", () => {
    const rig = brings(handled50(), stretch(1, 1));
    const old = comes(rig, copy(60)).last("mail");
    ack(says(rig, 1, "handled"));
    answerTo(rig, old, { result: page([copy(60)], 60n, { given_again: stretch(1, 1) }) });
    expect(given(rig)).toHaveLength(1);
    ack(rig.word("m60", "handled"));
    expect(named(rig)).toEqual([one(1)]);
  });

  test("RC16: a finished prefix goes on past what is not shown, and waits before what the host puts off", () => {
    const btw = JSON.stringify({
      ...JSON.parse(envelopeText("m5")),
      payload: JSON.stringify({ delivery: { mode: "btw" } }),
    });
    const rig = brings(handled50(), [
      again(1),
      { ...copy(2), kind: "unreadable", fault: "broken", given_at: G } as SessionGivenCopy,
      again(3),
      again(4),
      again(5, G, { body: btw } as Partial<SessionMailCopy>),
      again(6),
    ]);
    expect(given(rig)).toEqual([1, 3, 4, 6].map((seq) => `m${seq} ${G}`));
    says(rig, 1, "handled-before");
    says(rig, 3, "not-now");
    says(rig, 4, "handled");
    says(rig, 6, "never");
    comes(rig, copy(51, { before: 50n }));
    expect(messages(rig).at(-1)).toBe("m51");
    ack(rig);
    expect(named(rig)).toEqual([one(2)]);
    rig.answer("mail", empty([again(3), again(4), again(5), again(6)], 51n));
    rig.advance(5_000);
    expect(given(rig)).toHaveLength(5);
    says(rig, 3, "handled");
    expect(named(rig).at(-1)).toEqual(one(6));
    expect(rig.calls("refuse")).toEqual([]);
  });

  test("RC16: a message that was dropped holds the others until a later read shows that it comes no more", () => {
    const rig = brings(handled50(), stretch(100, 115));
    says(rig, 100, "not-now");
    for (let seq = 101; seq <= 115; seq++) says(rig, seq, "handled");
    expect(named(rig)).toEqual([]);
    reconnect(rig).answer("mail", empty(stretch(101, 116)));
    expect(named(rig)).toEqual([one(115)]);
    says(rig, 116, "handled");
    ack(rig);
    rig.answer("mail", empty(stretch(116, 119)));
    expect(given(rig).slice(16)).toEqual([116, 117, 118, 119].map((seq) => `m${seq} ${G}`));
    for (const seq of [117, 118, 119]) says(rig, seq, "handled");
    ack(rig);
    expect(named(rig).at(-1)).toEqual(one(119));
    expect(named(rig).every(({ seq }) => seq > 0n)).toBe(true);
  });

  test("RC17: a message given again at two times comes twice, and a receipt for the first settles nothing of the second", () => {
    const rig = brings(handled50(), [again(1, G)]);
    says(rig, 1, "handled");
    const receipt = rig.last("receipt");
    expect(named(rig)).toEqual([one(1, G)]);
    flag(rig);
    answerTo(rig, rig.last("receipt"), {
      result: { mailbox_id: "m1", log_id: "l1", places: new Map([[session, zero]]) },
    });
    rig.answer("mail", empty([again(1, G + 1)]));
    expect(given(rig)).toEqual([`m1 ${G}`, `m1 ${G + 1}`]);
    answerTo(rig, receipt, {
      result: { mailbox_id: "m1", log_id: "l1", places: new Map([[session, zero]]) },
    });
    says(rig, 1, "handled", G + 1);
    expect(named(rig)).toEqual([one(1, G), one(1, G + 1)]);
  });

  test("RC18: a copy that a server brought late is confirmed by itself beside an open stretch", () => {
    const rig = brings(handled50(), [again(1), again(2), again(2, G + 1), again(3)]);
    expect(given(rig)).toEqual([`m1 ${G}`, `m2 ${G}`, `m2 ${G + 1}`, `m3 ${G}`]);
    says(rig, 2, "handled", G + 1);
    says(rig, 3, "handled");
    expect(named(rig)).toEqual([one(2, G + 1)]);
  });

  test("RC19: a message at two numbers of one stretch comes once, and both are confirmed", () => {
    const twice = [again(1), again(2, G, { message_id: "m1" } as Partial<SessionMailCopy>)];
    const open = brings(handled50(), twice);
    says(open, 1, "handled");
    expect(given(open)).toEqual([`m1 ${G}`]);
    expect(named(open)).toEqual([one(2)]);

    const later = brings(handled50(), twice.slice(0, 1));
    says(later, 1, "handled");
    ack(later).answer("mail", empty(twice.slice(1)));
    expect(given(later)).toEqual([`m1 ${G}`]);
    expect(named(later)).toEqual([one(1), one(2)]);
  });

  test("RC20: a heartbeat starts one read, and the answer to each receipt the next one", () => {
    const rig = flag(handled50());
    expect(rig.calls("mail")).toHaveLength(1);
    rig.answer("mail", empty(stretch(1, 2)));
    for (let n = 0; n < 3; n++) flag(rig);
    expect(rig.calls("mail")).toHaveLength(1);
    says(rig, 1, "handled");
    const old = beat(rig, known(70n)).last("mail");
    expect(rig.calls("mail")).toHaveLength(2);
    ack(rig);
    says(rig, 2, "handled");
    ack(rig);
    expect(rig.calls("mail")).toHaveLength(2);
    answerTo(rig, old, {
      result: page([], 70n, { given_again: stretch(1, 2), retry_after_ms: 4_000 }),
    });
    expect(rig.calls("mail")).toHaveLength(2);
    rig.advance(rig.now + 4_000);
    expect(rig.calls("mail")).toHaveLength(3);
    rig.answer("mail", empty(stretch(3, 4), 70n));
    expect(given(rig)).toEqual([1, 2, 3, 4].map((seq) => `m${seq} ${G}`));
    expect(rig.calls("mail")).toHaveLength(3);
  });

  test("RC20: where a page brings nothing of what a heartbeat tells, the next heartbeat starts the next read", () => {
    const rig = brings(handled50(), []);
    rig.advance(20_000);
    expect(rig.calls("mail")).toHaveLength(1);
    brings(rig, []);
    expect(rig.calls("mail")).toHaveLength(2);
  });

  test("RC21: a message that leaves before it reached the host holds the ones above it until a later read brings it", () => {
    const isX = ({ seq }: SessionGivenCopy): boolean => seq === 100n;
    const left = leaveGiven(takeGiven(NONE_GIVEN, 1, stretch(100, 101)), 2, isX);
    const next = nextGiven(left, 0).next;
    expect(next?.item.seq).toBe(101n);
    const done = finishGiven(left, next?.key ?? "");
    expect(finishedGiven(done)).toEqual([]);
    expect(finishedGiven(takeGiven(done, 2, stretch(101, 102)))).toEqual([]);
    expect(finishedGiven(takeGiven(done, 3, stretch(101, 102)))).toEqual([one(101)]);
    const back = takeGiven(done, 3, stretch(100, 101));
    expect(finishedGiven(back)).toEqual([]);
    expect(finishedGiven(finishGiven(back, nextGiven(back, 0).next?.key ?? ""))).toEqual([
      one(101),
    ]);
  });

  test("a message put off after a lost connection is given again only by a page", () => {
    const rig = brings(handled50(), stretch(1, 1));
    reconnect(rig).answer("mail", empty());
    says(rig, 1, "not-now");
    rig.advance(20_000);
    expect(given(rig)).toHaveLength(1);
    brings(rig, stretch(1, 1));
    expect(given(rig)).toHaveLength(2);
  });

  test("rule 24: what is given again of a replaced session ends when that session wakes", () => {
    const rig = handlesAll(
      reads(after({ [A]: { status: "taken" } }), pageOf({ [A]: 3, [session]: 0 }))
    );
    const copies = [1, 2].map((seq) => ({ ...mailOf(A, seq), given_at: G }) as SessionGivenCopy);
    beat(rig, {
      ...known(),
      newest: new Map([
        [A, 3n],
        [session, 0n],
      ]),
      given_again: true,
    });
    rig.answer("mail", pageOf({ [A]: 3, [session]: 0 }, [], { given_again: copies }));
    expect(rig.given().map(({ item }) => "from" in item && item.from)).toEqual([A, A]);
    rig.event({ kind: "word", call: rig.given()[0]?.call ?? 0, word: "not-now" }).run();
    beat(rig, known());
    rig.event({ kind: "word", call: rig.given()[1]?.call ?? 0, word: "handled" }).run();
    rig.advance(rig.now + 20_000);
    expect(shown(rig)).toEqual(["A1", "A2"]);
    expect(named(rig)).toEqual([]);
  });
});

test("RD12: the answer to a read from before a put-off ends no new reading, and the next one brings all in order", () => {
  const rig = after({ [A]: { status: "taken" } });
  const five = pageOf({ [A]: 5, [session]: 0 }, some(A, 1, 5));
  reads(rig, five);
  reads(reconnect(rig), five);
  const old = beat(rig, names({ [A]: 6, [session]: 1 })).last("mail");
  expect(afterOf(rig)).toEqual({ A: 5, own: 0 });
  rig.word("A1", "handled");
  for (const { message_id } of some(A, 2, 5)) rig.word(message_id, "not-now");
  const late = pageOf({ [A]: 6, [session]: 1 }, [mailOf(A, 6), mailOf(session, 1)]);
  answerTo(rig, old, { result: late });
  expect(shown(rig)).toEqual(["A1", "A2", "A3", "A4", "A5"]);
  rig.advance(5_000);
  expect(afterOf(rig)).toEqual({});
  reads(rig, pageOf({ [A]: 6, [session]: 1 }, [...some(A, 2, 6), mailOf(session, 1)]));
  expect(shown(rig).slice(5)).toEqual(["A2", "A3", "A4", "A5", "A6", "own1"]);
});
