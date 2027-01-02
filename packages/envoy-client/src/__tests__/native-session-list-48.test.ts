import { expect, test } from "bun:test";
import type { SessionMailPage } from "@legion/contracts/envoy-native";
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
  session,
} from "../../test/native/session-bench";
import type { SessionAct } from "../native/session";

const MINUTE = 60_000;
const TEN_MINUTES = 10 * MINUTE;

type Verb = Extract<SessionAct, { kind: "call" }>["request"]["verb"];
type Service = Partial<Record<Verb, () => Parameters<typeof answerTo>[2] | undefined>>;

const named = (seq: number, message_id: string, change: Parameters<typeof copy>[1] = {}) =>
  copy(seq, { message_id, ...change });
const places = (rig: Rig): readonly bigint[] =>
  rig
    .calls("receipt")
    .flatMap(({ request }) =>
      request.verb === "receipt" ? (request.request.places.get(session)?.seq ?? []) : []
    )
    .filter((place) => place > 0n);
const refused = (rig: Rig): readonly number[] =>
  rig
    .calls("refuse")
    .flatMap(({ request }) => (request.verb === "refuse" ? [Number(request.request.seq)] : []));
const told = (rig: Rig, kind: string): number =>
  rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === kind).length;
const gapsGiven = (rig: Rig): number =>
  rig.given().filter(({ item }) => item.kind === "gap").length;
const isOut = (rig: Rig, kind: Verb): boolean =>
  rig.state.attempts.some((attempt) => attempt.kind === kind);

function serves(rig: Rig, service: Service, ms: number): Rig {
  const passed = new Set<number>();
  const answers = { receipt: () => ({ result: currentReceipt(rig) }), ...service };
  for (const until = rig.now + ms; ; rig.advance(Math.min(until, rig.at ?? until))) {
    for (;;) {
      saveAll(rig);
      const call = rig.acts.find(
        (act) =>
          act.kind === "call" &&
          !passed.has(act.call) &&
          rig.state.attempts.some((open) => open.call === act.call)
      );
      if (call?.kind !== "call") break;
      passed.add(call.call);
      if (passed.size > 5_000) throw new Error("the calls go round");
      const answer = answers[call.request.verb]?.();
      if (answer !== undefined) answerTo(rig, call, answer);
    }
    if (rig.now >= until) return rig;
  }
}

function readTo(seq: number): Rig {
  const rig = idle();
  saveAll(rig);
  beat(rig, known(BigInt(seq))).answer("mail", page([], BigInt(seq)));
  return ack(rig);
}

test("NF8: a message that the program before has handled goes to a host that does not take its mode, and has a receipt and no refusal", () => {
  const body = JSON.stringify({
    ...JSON.parse(String(Reflect.get(copy(1), "body"))),
    payload: JSON.stringify({ delivery: { mode: "btw" } }),
  });
  const rig = new Rig().start().answer("mail", page([copy(1, { body })]));
  expect(messages(rig)).toEqual(["m1"]);
  rig.word("m1", "handled-before");
  expect(places(rig)).toEqual([1n]);
  expect(refused(rig)).toEqual([]);
});

function confirmedTo7(): Rig {
  const rig = new Rig().start().answer("mail", page([copy(5), copy(7)]));
  saveAll(rig);
  ack(rig.word("m5", "handled").word("m7", "handled"));
  while (isOut(rig, "receipt")) ack(rig);
  expect(places(rig).at(-1)).toBe(7n);
  return rig;
}

test("LO17: a hidden 6 without a readable id brings one read, and no receipt passes 6 before its page", () => {
  const rig = confirmedTo7();
  const reads = rig.calls("mail").length;
  const sent = places(rig).length;
  rig.event({ kind: "live-unreadable", own: true, mailbox: { id: "m1", seq: 6n } }).run();
  comes(rig, copy(8)).advance(rig.now + 4_000);
  expect(rig.calls("mail")).toHaveLength(reads + 1);
  if (messages(rig).includes("m8")) rig.word("m8", "handled");
  expect(places(rig).slice(sent)).toEqual([]);
  rig.answer("mail", page([copy(6), copy(7), copy(8)]));
  expect(messages(rig).filter((id) => id === "m6")).toHaveLength(1);
});

test("LO17: a 6 that comes only after the receipt for the gap may stay lost, and the host has heard of the gap", () => {
  const rig = confirmedTo7();
  beat(rig, { ...known(7n), gaps: true }).answer("mail", page([], 7n, { gaps: [gap()] }));
  ack(giveGap(rig, "handled"));
  while (isOut(rig, "receipt")) ack(rig);
  comes(rig, copy(6));
  const shows = () => ({ result: page([copy(5), copy(6), copy(7)]) });
  const reads = rig.calls("mail").length;
  serves(rig, { mail: shows }, MINUTE);
  expect(gapsGiven(rig)).toBe(1);
  expect(rig.calls("mail").length - reads).toBeLessThanOrEqual(1);
  expect(told(rig, "mail-silent")).toBe(0);
});

type Drops = readonly [name: string, (rig: Rig, seq: number, id: string) => Rig];

const COPIES: readonly Drops[] = [
  [
    "cannot be read",
    (rig, seq) =>
      rig
        .event({ kind: "live-unreadable", own: true, mailbox: { id: "m1", seq: BigInt(seq) } })
        .run(),
  ],
  [
    "is a gap",
    (rig, seq) => comes(rig, { kind: "gap", seq: BigInt(seq) } as Parameters<typeof comes>[1]),
  ],
  ["is out of line", (rig, seq, id) => comes(rig, named(seq, id, { before: BigInt(seq + 4) }))],
  ["is from before the list", (rig, seq, id) => comes(rig, named(seq, id, { list_seq: 0n }))],
];

function anotherHasNumber1(drops: (rig: Rig) => void, isFirst: boolean): void {
  const rig = idle();
  saveAll(rig);
  if (isFirst) drops(rig);
  const older = isOut(rig, "mail") ? rig.last("mail") : undefined;
  comes(rig, named(1, "X"));
  if (!isFirst) drops(rig);
  expect(messages(rig)).toEqual(["X"]);
  rig.word("X", "handled");
  rig.advance(rig.now + 4_000);
  expect(places(rig)).toEqual([]);
  const shows = { result: page([named(1, "Y")]) };
  if (older !== undefined) answerTo(rig, older, shows);
  expect(places(rig)).toEqual([]);
  serves(rig, { mail: () => shows }, 10_000);
  expect(messages(rig)).toEqual(["X", "Y"]);
  expect(places(rig)).toEqual([]);
  rig.word("Y", "handled");
  expect(places(rig)).toEqual([1n]);
}

for (const isFirst of [true, false])
  test.each(COPIES)(
    `LV16: no receipt names 1 before a page shows who has it, where a live copy that %s comes ${isFirst ? "before" : "after"} the old one of X`,
    (_, drops) => anotherHasNumber1((rig) => drops(rig, 1, "Y"), isFirst)
  );

test("LV16: no receipt names 1 before a page shows who has it, where a live copy comes before the first page of a connection and the old one of X after it", () =>
  anotherHasNumber1((rig) => comes(reconnect(rig), named(1, "Y")).answer("mail", page()), true));

const FULL = { gaps_full: true, gaps: [gap()] } as const;
const HOLDING: readonly (readonly [string, Partial<SessionMailPage>, (rig: Rig) => Rig])[] = [
  ["names a wait", { retry_after_ms: 10_000 }, (rig) => rig.advance(rig.now + 10_000)],
  [
    "has gaps_full and names a wait",
    { ...FULL, retry_after_ms: 10_000 },
    (rig) => giveGap(rig, "handled").advance(rig.now + 10_000),
  ],
  ["has gaps_full", FULL, (rig) => giveGap(rig, "handled")],
];

for (const isBefore of [true, false])
  test.each(HOLDING)(
    `LV16: the host gets Y alone, and no receipt names 1 before the next page, where Y comes live behind a page that %s, and X ${isBefore ? "before" : "after"} that is over`,
    (_, rest, ends) => {
      const rig = idle();
      saveAll(rig);
      beat(rig, { ...known(), gaps: true }).answer("mail", page([], 0n, rest));
      comes(rig, named(1, "Y"));
      if (isBefore) comes(rig, named(1, "X"));
      ends(rig);
      expect(isOut(rig, "mail")).toBe(true);
      if (!isBefore) comes(rig, named(1, "X"));
      rig.advance(rig.now + 4_000);
      expect(messages(rig)).toEqual([]);
      expect(places(rig)).toEqual([]);
      const mail = () => ({ result: page([named(1, "Y")]) });
      serves(rig, { mail }, 10_000);
      expect(messages(rig)).toEqual(["Y"]);
      expect(places(rig)).toEqual([]);
      serves(rig.word("Y", "handled"), { mail }, 10_000);
      expect(messages(rig)).toEqual(["Y"]);
      expect(places(rig).at(-1)).toBe(1n);
    }
  );

const oldY = (rig: Rig): Rig => comes(rig, named(41, "Y", { log_seq: 501n }));
const newX = (rig: Rig): Rig => comes(rig, named(41, "X", { log_seq: 500n }));

function with40(open = 0): Rig {
  const rig = readTo(39 - open);
  for (let seq = 40 - open; seq < 40; seq += 1) comes(rig, copy(seq));
  return comes(rig, named(40, "N", { log_seq: 502n }));
}

function xHasNumber41(rig: Rig): void {
  expect(messages(rig).slice(-1)).toEqual(["Y"]);
  const passes = () => places(rig).filter((place) => place > 40n);
  rig.word("Y", "handled").advance(rig.now + 4_000);
  expect(passes()).toEqual([]);
  const mail = () => ({ result: page([named(41, "X", { log_seq: 500n })]) });
  serves(rig, { mail }, 10_000);
  expect(messages(rig).slice(-2)).toEqual(["Y", "X"]);
  expect(passes()).toEqual([]);
  rig.word("X", "handled");
  expect(passes()).toEqual([41n]);
}

for (const isFirst of [true, false])
  test.each(COPIES)(
    `LV16: a copy with a higher place in the log ends no hold on a number, and comes ${isFirst ? "before" : "after"} a live copy that %s`,
    (_, drops) => {
      const rig = ack(with40().word("N", "handled"));
      if (isFirst) oldY(rig);
      drops(rig, 41, "X");
      if (!isFirst) oldY(rig);
      xHasNumber41(rig);
    }
  );

test("LV16: a copy with a higher place in the log ends no hold on the number of one that came before the first page of a connection", () => {
  const rig = reconnect(ack(with40().word("N", "handled")));
  newX(rig).answer("mail", page([], 40n));
  xHasNumber41(oldY(rig));
});

test("LV16: a copy with a higher place in the log ends no hold on the number of one that came before the rest of a page", () => {
  const rig = readTo(39);
  const shows = page([named(40, "N", { log_seq: 502n })]);
  beat(rig, known(40n)).answer("mail", { ...shows, more: true });
  ack(rig.word("N", "handled"));
  newX(rig).answer("mail", page([], 40n));
  xHasNumber41(oldY(rig));
});

test("LV16: a message whose copy came in the wait that a page names reaches the host by the next page, and no receipt names its number before", () => {
  const rig = ack(with40().word("N", "handled"));
  beat(rig, known(41n));
  if (!isOut(rig, "mail")) rig.advance(rig.now + 5_000);
  newX(rig.answer("mail", page([], 40n, { retry_after_ms: 10_000 })));
  oldY(rig.advance(rig.now + 10_000));
  expect(messages(rig)).not.toContain("X");
  for (const id of messages(rig).slice(1)) rig.word(id, "handled");
  rig.advance(rig.now + 4_000);
  expect(places(rig).at(-1)).toBe(40n);
  const mail = () => ({ result: page([named(41, "X", { log_seq: 500n })]) });
  serves(rig, { mail }, 10_000);
  expect(messages(rig).at(-1)).toBe("X");
  expect(places(rig).at(-1)).toBe(40n);
  rig.word("X", "handled");
  expect(places(rig).at(-1)).toBe(41n);
});

test("LV16: a copy with a higher place in the log ends no hold on the number of one that came behind a put-off one", () => {
  const rig = with40().word("N", "not-now");
  newX(rig);
  rig.advance(rig.now + 5_000).word("N", "handled");
  xHasNumber41(oldY(rig));
});

test("LV16: a copy with a higher place in the log ends no hold on the number of one that came while sixteen were open", () => {
  const rig = with40(15);
  newX(rig);
  for (const id of messages(rig)) rig.word(id, "handled");
  xHasNumber41(oldY(rig));
});

test("LV17: the host keeps a message that came live under the number of another one and that the service has lost since", () => {
  const rig = readTo(40);
  comes(rig, named(41, "X"));
  reconnect(rig).answer("mail", page([], 40n));
  comes(rig, named(41, "Z"));
  expect(messages(rig)).toEqual(["X", "Z"]);
  serves(rig, { mail: () => ({ result: page([], 41n) }) }, 10_000);
  rig.word("Z", "handled");
  rig.word("X", "handled");
  serves(rig, { mail: () => ({ result: page([], 41n) }) }, 10_000);
  expect(messages(rig)).toEqual(["X", "Z"]);
  expect(places(rig).at(-1)).toBe(41n);
  expect(currentReceipt(rig).handled).toMatchObject({ message_id: "Z" });
});

test.each([true, false])(
  "LO18: no refusal goes under a late number that a page has given to another message, and it goes under the new one: %p",
  (isShown) => {
    const rig = idle();
    saveAll(rig);
    comes(rig, named(2, "X", { before: 0n }));
    comes(rig, named(1, "X"));
    const shows = [named(1, "Y"), ...(isShown ? [named(3, "X")] : [])];
    reconnect(rig).answer("mail", page(shows));
    expect(messages(rig)).toEqual(["X", "Y"]);
    rig.word("X", "never");
    expect(refused(rig)).toEqual(isShown ? [3] : []);
    rig.word("Y", "handled");
    expect(places(rig).at(-1)).toBe(1n);
  }
);

test("LO18: a refusal whose number a page gives to another message goes once its message comes under a new one", () => {
  const rig = idle();
  saveAll(rig);
  comes(rig, named(1, "X")).word("X", "never");
  const refusal = { code: "unavailable", retry_after_ms: 1_000 } as const;
  answerTo(rig, rig.last("refuse"), { refusal });
  reconnect(rig).answer("mail", page([], 0n));
  const sent = places(rig).length;
  const before = refused(rig).length;
  comes(rig, named(1, "Y")).word("Y", "handled");
  rig.advance(rig.now + 2_000);
  expect(refused(rig)).toHaveLength(before);
  expect(places(rig).slice(sent)).toEqual([]);
  serves(rig, { mail: () => ({ result: page([named(1, "Y")]) }) }, 10_000);
  expect(refused(rig)).toHaveLength(before);
  expect(places(rig).slice(sent)).toEqual([1n]);
  comes(rig, named(2, "X"));
  expect(refused(rig).slice(before)).toEqual([2]);
});

test("RD15: pages that say more and name only the mailbox of another session are read with growing pauses for ten minutes", () => {
  const rig = beat(idle(), known(1n));
  const other = new Map([["another session", { seq: 9n, log_seq: 90n, log_id: "l1" }]]);
  const at: number[] = [];
  const mail = () => {
    at.push(rig.now / 1_000);
    return { result: page([], 0n, { through: other, more: true }) };
  };
  serves(rig, { mail }, TEN_MINUTES);
  const steady = Array.from({ length: 19 }, (_, n) => 35 + 30 * n).filter((time) => time <= 600);
  expect(at).toEqual([0, 5, 15, ...steady]);
  expect(messages(rig)).toEqual([]);
});

test("RD16: a page after 5 that shows a finished 4 again tells its gap, gives no 4 and is named in the log", () => {
  const rig = new Rig().start().answer("mail", page([copy(4), copy(5)]));
  saveAll(rig);
  ack(rig.word("m4", "handled").word("m5", "handled"));
  while (isOut(rig, "receipt")) ack(rig);
  beat(rig, { ...known(5n), gaps: true });
  expect(rig.last("mail").request).toMatchObject({ request: { after: new Map([[session, 5n]]) } });
  rig.answer("mail", page([copy(4)], 5n, { gaps: [gap()] }));
  expect(gapsGiven(rig)).toBe(1);
  expect(messages(rig)).toEqual(["m4", "m5"]);
  expect(rig.acts.filter((act) => act.kind === "line").map(({ what }) => what)).toEqual([
    "copy-below-read",
  ]);
});

test.each([false, true])(
  "GP10: a loss that a page named which the sign-in for another log has dropped is heard once, under its new id, with a live copy between: %p",
  (isLive) => {
    const rig = readTo(40);
    beat(rig, { ...known(40n), gaps: true });
    const late = rig.last("mail");
    beat(rig, { ...known(40n), log_id: "l2", list_seq: null });
    rig.answer("list", { status: "no_list", last_write: null });
    answerTo(rig, late, { result: page([], 41n, { gaps: [{ ...gap(), last_lost: 41n }] }) });
    expect(gapsGiven(rig)).toBe(0);
    saveAll(rig);
    rig.event({ kind: "whole", words: [] }).run();
    saveAll(rig);
    rig.answer("list", { ...STORED, list: { ...list, log_id: "l2" } });
    saveAll(rig);
    if (isLive) comes(rig, copy(41, { log_id: "l2" }));
    if (messages(rig).includes("m41")) rig.word("m41", "handled");
    rig.advance(rig.now + 4_000);
    expect(places(rig).filter((place) => place > 40n)).toEqual([]);
    const gaps = [{ ...gap(11), last_lost: 41n }];
    const shows = { result: page([], 41n, { log_id: "l2", gaps }) };
    serves(rig, { mail: () => shows }, 10_000);
    expect(gapsGiven(rig)).toBe(1);
    serves(giveGap(rig, "handled"), { mail: () => shows }, 1_000);
    expect(places(rig).at(-1)).toBe(41n);
  }
);

test.each([false, true])(
  "RC22: a message that is put off while its mailbox is read anew comes again after 5 seconds, its number given to another one: %p",
  (isTaken) => {
    const rig = idle();
    saveAll(rig);
    comes(rig, copy(1)).word("m1", "handled");
    ack(comes(rig, named(3, "X", { before: 1n })));
    comes(rig, named(2, "W", { before: 1n }));
    expect(rig.last("mail").request).toMatchObject({ request: { after: new Map() } });
    expect(isOut(rig, "mail")).toBe(true);
    rig.word("X", "not-now");
    const again = () => messages(rig).filter((id) => id === "X").length;
    const shows = isTaken ? page([named(3, "Y", { before: 1n })]) : page([], 1n);
    const mail = () => ({ result: shows });
    serves(rig, { mail }, 4_999);
    expect(again()).toBe(1);
    serves(rig, { mail }, 1_251);
    expect(again()).toBe(2);
    if (isTaken) rig.word("Y", "handled");
    serves(rig, { mail }, 1_000);
    expect(places(rig).at(-1)).toBe(isTaken ? 3n : 1n);
    const receipts = places(rig).length;
    rig.word("X", "handled");
    serves(rig, { mail }, 1_000);
    expect(
      places(rig)
        .slice(receipts)
        .filter((place) => place > (isTaken ? 3n : 1n))
    ).toEqual([]);
  }
);

test("RC23: a receipt for 16 whose answer a break has lost goes at once, though the second page comes before the answer to the receipt for the first", () => {
  const copies = Array.from({ length: 16 }, (_, n) => copy(n + 1));
  const rig = new Rig().start().answer("mail", page(copies));
  saveAll(rig);
  for (const { message_id } of copies) rig.word(message_id, "handled");
  ack(rig);
  expect(places(rig).at(-1)).toBe(16n);
  reconnect(rig).event({ kind: "end", withinMs: 5_000 }).run();
  rig.answer("mail", page(copies.slice(1, 9), 9n, { more: true }));
  const first = rig.last("receipt");
  expect(places(rig).at(-1)).toBe(9n);
  rig.answer("mail", page(copies.slice(9)));
  if (rig.last("receipt").call === first.call) ack(rig);
  expect([rig.now, places(rig).at(-1)]).toEqual([0, 16n]);
  expect(rig.acts.some(({ kind }) => kind === "end-presence")).toBe(false);
  ack(rig);
  expect(rig.acts.some(({ kind }) => kind === "end-presence")).toBe(true);
});

const inL2 = { ...STORED, list: { ...list, log_id: "l2" } };

function movedToL2(): Rig {
  const rig = idle();
  saveAll(rig);
  beat(rig, { ...known(), log_id: "l2", list_seq: null });
  rig.answer("list", inL2);
  saveAll(rig);
  rig.answer("mail", page([], 0n, { log_id: "l2" }));
  return isOut(rig, "receipt") ? ack(rig) : rig;
}

test("LO19: a late copy of the log before brings one read, and three of them at most one sign-in", () => {
  const rig = movedToL2();
  const [lists, reads] = [rig.calls("list").length, rig.calls("mail").length];
  const service = {
    list: () => ({ result: inL2 }),
    mail: () => ({ result: page([], 0n, { log_id: "l2" }) }),
  };
  serves(comes(rig, copy(1)), service, 1_000);
  expect(rig.calls("mail").length - reads).toBe(1);
  for (const seq of [2, 3]) serves(comes(rig, copy(seq)), service, 1_000);
  expect(rig.calls("list").length - lists).toBeLessThanOrEqual(1);
});

test("LO19: a late copy of the log that the service has gone back to brings one read, and its page the sign-in", () => {
  const rig = movedToL2();
  const [lists, reads] = [rig.calls("list").length, rig.calls("mail").length];
  comes(rig, copy(1));
  const signIns = () => rig.calls("list").length - lists;
  expect(rig.calls("mail").length - reads + signIns()).toBe(1);
  if (signIns() === 0) rig.answer("mail", page([copy(1)]));
  expect(signIns()).toBe(1);
  expect(rig.last("list").request).toMatchObject({ request: { start: true } });
  rig.answer("list", STORED);
  serves(rig, { mail: () => ({ result: page([copy(1)]) }) }, 1_000);
  expect(messages(rig)).toEqual(["m1"]);
  expect(signIns()).toBe(1);
});

const deferring = (count: number, retry_after_ms: number) => {
  const topics = Array.from({ length: count }, (_, n) => `T${n}`);
  const rig = idle();
  saveAll(rig);
  const changes = topics.map((topic) => ({ id: topic, topic, kind: "follow" as const }));
  rig.event({ kind: "changes", changes }).run();
  return { rig, later: () => ({ result: { ...STORED, later: { topics, retry_after_ms } } }) };
};

test.each([
  { topics: 1, ms: 1_000 },
  { topics: 3, ms: 5_000 },
])(
  "HB14: beside $topics topics that wait for $ms ms again and again for 15 minutes, a lost push is read within 10 seconds",
  ({ topics, ms }) => {
    const { rig, later } = deferring(topics, ms);
    serves(rig, { list: later, mail: () => ({ result: page() }) }, 15 * MINUTE);
    beat(rig, known(1n));
    serves(rig, { list: later, mail: () => ({ result: page([copy(1)]) }) }, 10_000);
    expect(messages(rig)).toEqual(["m1"]);
  }
);

test("HB14: a receipt goes within 10 seconds beside such a topic and reads that bring nothing", () => {
  const { rig, later } = deferring(1, 1_000);
  comes(rig, copy(1));
  beat(rig, known(9n));
  const service = { list: later, mail: () => ({ result: page([], 1n) }) };
  serves(rig, service, 15 * MINUTE).word("m1", "handled");
  serves(rig, service, 10_000);
  expect(places(rig).at(-1)).toBe(1n);
});

test("HB15: 300 hidden copies before the first visible one of a mailbox that came back under a new id are no standstill", () => {
  const rig = readTo(500);
  const mailbox_id = "m2";
  beat(reconnect(rig), { ...known(301n), mailbox_id });
  for (let through = 10; through <= 300; through += 10) {
    rig.advance(rig.now + 40_000);
    rig.answer("mail", page([], BigInt(through), { more: true, mailbox_id }));
    while (isOut(rig, "receipt")) ack(rig);
  }
  rig.answer("mail", page([copy(301)], 301n, { mailbox_id }));
  expect(messages(rig)).toEqual(["m301"]);
  expect(told(rig, "mail-silent")).toBe(0);
});

test("HB17: a refusal that has to wait ten minutes is told after two, though another one is answered each minute", () => {
  const rig = idle();
  saveAll(rig);
  comes(rig, named(1, "A")).word("A", "never");
  const from = rig.now;
  const refusal = { code: "unavailable", retry_after_ms: TEN_MINUTES } as const;
  answerTo(rig, rig.last("refuse"), { refusal });
  for (let n = 2; n <= 4; n += 1) {
    comes(rig, copy(n)).word(`m${n}`, "never").answer("refuse", { status: "refused" });
    const until = from + (n - 1) * MINUTE;
    rig.advance(until - 1);
    expect(told(rig, "receipts-silent")).toBe(until > from + 2 * MINUTE ? 1 : 0);
    rig.advance(until);
  }
  expect(told(rig, "receipts-silent")).toBe(1);
});

test.each([false, true])(
  "HB17: a list without an answer is standing mail only where another log is named: %p",
  (isOtherLog) => {
    const rig = idle();
    saveAll(rig);
    beat(rig, { ...known(), ...(isOtherLog ? { log_id: "l2" } : {}), list_seq: 5n });
    expect(isOut(rig, "list")).toBe(true);
    for (let n = 1; n <= 8; n += 1) {
      comes(rig, copy(n, isOtherLog ? { log_id: "l2" } : {}));
      if (messages(rig).includes(`m${n}`)) ack(rig.word(`m${n}`, "handled"));
      rig.advance(n * 30_000 - 1);
      expect(told(rig, "mail-silent")).toBe(isOtherLog && n > 4 ? 1 : 0);
      rig.advance(n * 30_000);
    }
    expect(messages(rig)).toHaveLength(isOtherLog ? 0 : 8);
  }
);

const presenceEnds = (rig: Rig): number =>
  rig.acts.filter(({ kind }) => kind === "end-presence").length;
const ends = (rig: Rig): boolean =>
  rig.calls("list").some(({ request }) => "end" in request.request);
const WITHIN = 20_000;
const SHARE = 2_000;
const handledApart = (): Rig => {
  const rig = idle();
  saveAll(rig);
  return comes(rig, copy(1)).event({ kind: "down" }).run().word("m1", "handled");
};
const standing = (log_id: string) => ({ ...list, log_id, list_seq: 2n });
const LIST_ANSWERS = [
  ["stored", () => ({ ...STORED, list: standing("l2") })],
  ["changed", () => ({ status: "changed", context_id: "c", list: standing("l2") })],
  ["not answered", () => undefined],
] as const;

for (const more of [false, true])
  test.each(LIST_ANSWERS)(
    `EN7: a receipt goes before the end where the sign-in for another log is %s, its page with more: ${more}`,
    (_, answer) => {
      const rig = handledApart().event({ kind: "up" }).run();
      const receipts = places(rig).length;
      beat(rig, { ...known(1n), log_id: "l2", list_seq: null });
      rig.answer("mail", more ? page([], 0n, { more }) : page([copy(1)]));
      rig
        .advance(rig.now + 50)
        .event({ kind: "end", withinMs: WITHIN })
        .run();
      const until = rig.now + WITHIN - SHARE;
      const result = answer();
      const mail = (): { readonly result: SessionMailPage } => ({
        result: page([copy(1)], 1n, { log_id: result === undefined ? "l1" : "l2" }),
      });
      const sent: number[] = [];
      const receipt = () => {
        sent.push(presenceEnds(rig));
        return { result: currentReceipt(rig) };
      };
      serves(
        rig,
        { mail, receipt, list: () => (result === undefined ? undefined : { result }) },
        until - rig.now
      );
      expect(places(rig).slice(receipts)).toEqual([1n]);
      expect(sent).not.toContain(1);
      expect(presenceEnds(rig)).toBe(1);
    }
  );

function underNewRights(isOwed: boolean): Rig {
  const rig = isOwed ? handledApart() : idle();
  saveAll(rig);
  rig.event({ kind: "rights" }).event({ kind: "up" }).run();
  expect([isOut(rig, "list"), isOut(rig, "mail")]).toEqual([true, false]);
  return rig.event({ kind: "end", withinMs: WITHIN }).run();
}

test("EN8: after the stored of a list for new rights one read and the receipt go before the end", () => {
  const rig = underNewRights(true);
  const reads = rig.calls("mail").length;
  const receipts = places(rig).length;
  expect(presenceEnds(rig)).toBe(0);
  rig.answer("list", { ...STORED, list: standing("l1") }).answer("mail", page([copy(1)]));
  expect(rig.calls("mail")).toHaveLength(reads + 1);
  expect([places(rig).slice(receipts), presenceEnds(rig)]).toEqual([[1n], 0]);
  ack(rig);
  expect([rig.now, presenceEnds(rig), ends(rig)]).toEqual([0, 1, true]);
});

test.each(["changed", "not answered"])(
  "EN8: where a list for new rights is %s, the end goes within its bound",
  (how) => {
    const rig = underNewRights(true);
    expect(presenceEnds(rig)).toBe(0);
    if (how === "changed")
      rig.answer("list", { status: "changed", context_id: "c", list: standing("l1") });
    serves(rig, { mail: () => ({ result: page([copy(1)]) }) }, WITHIN - SHARE);
    expect([presenceEnds(rig), ends(rig)]).toEqual([1, true]);
  }
);

test("EN8: where nothing is owed, the end does not wait for a list for new rights", () => {
  expect(presenceEnds(underNewRights(false))).toBe(1);
});

test("LO20: a receipt that has not gone before the sign-in for another log goes before the end of the list", () => {
  const rig = comes(comes(idle(), copy(1)), copy(2));
  saveAll(rig);
  rig.word("m1", "handled").word("m2", "handled");
  expect(places(rig)).toEqual([1n]);
  beat(rig, { ...known(2n), log_id: "l2", list_seq: null });
  rig.answer("list", { ...STORED, list: standing("l2") });
  saveAll(rig);
  expect(places(rig)).toEqual([1n]);
  rig.event({ kind: "end", withinMs: WITHIN }).run();
  expect([presenceEnds(rig), ends(rig)]).toEqual([0, false]);
  const sent: boolean[] = [];
  const receipt = () => {
    sent.push(ends(rig));
    return { result: currentReceipt(rig) };
  };
  const shows = page([copy(1), copy(2)], 2n, { log_id: "l2" });
  serves(rig, { receipt, mail: () => ({ result: shows }) }, 1_000);
  expect(places(rig)).toEqual([1n, 2n]);
  expect(sent).not.toContain(true);
  expect([presenceEnds(rig), ends(rig)]).toEqual([1, true]);
});

test("SU10: a replaced session whose heartbeat names another log too signs in with no base, and after changed with the list of that log", () => {
  const rig = idle();
  saveAll(rig);
  comes(comes(rig, copy(1)), copy(2));
  rig.event({ kind: "down" }).run();
  rig.advance(rig.now + 6 * MINUTE).event({ kind: "up" });
  rig.run();
  const tryAgain = { refusal: { code: "unavailable", retry_after_ms: 1_000 } } as const;
  answerTo(rig, rig.last("mail"), tryAgain);
  const before = rig.calls("list").length;
  const asked = () =>
    rig
      .calls("list")
      .slice(before)
      .map(({ request }) => request.request);
  const word = { ...known(2n), log_id: "l2", replaces_wanted: true };
  beat(beat(rig, word), word);
  const signIn = { start: true, whole: false, add: [], remove: [] };
  expect(asked()).toMatchObject([{ ...signIn, base: null }]);
  rig.answer("list", { status: "changed", context_id: "c", list: standing("l2") });
  saveAll(rig);
  const base = { log_id: "l2", list_seq: 2n, write: list.write };
  expect(asked()).toMatchObject([{ base: null }, { ...signIn, base }]);
  rig.answer("list", { ...STORED, list: standing("l2") });
  const mail = () => ({ result: page([copy(3)], 3n, { log_id: "l2", gaps: [gap()] }) });
  serves(rig, { mail }, 10_000);
  expect(asked()).toHaveLength(2);
  expect(rig.last("mail").request).toMatchObject({ request: { after: new Map([[session, 0n]]) } });
  expect(gapsGiven(rig)).toBe(1);
  expect(messages(rig)).toEqual(["m1", "m2", "m3"]);
  expect(rig.state.whole).toBeUndefined();
});
