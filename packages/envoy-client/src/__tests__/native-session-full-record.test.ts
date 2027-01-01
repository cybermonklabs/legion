import { describe, expect, test } from "bun:test";
import type { SessionMailPage, SessionMailPageGap } from "@legion/contracts/envoy-native";
import { gapIdOf } from "../../test/native/hex-id";
import {
  A,
  after,
  mailOf,
  names,
  pageOf,
  shown,
  takesReceipt,
} from "../../test/native/replaced-bench";
import {
  ack,
  answerTo,
  beat,
  comes,
  copy,
  currentReceipt,
  gap,
  giveGap,
  known,
  list,
  messages,
  page,
  Rig,
  reconnect,
  STORED,
  session,
  zero,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";

const AGAIN = { code: "unavailable", retry_after_ms: 1_000 } as const;
const NO_ROOM = { ...AGAIN, gaps_full: true } as const;
const moved = (n: number): SessionMailPageGap => ({ ...gap(n), kind: "went_to", to: "q" });

const full = (
  gaps: readonly SessionMailPageGap[],
  rest: Partial<SessionMailPage> = {}
): SessionMailPage =>
  page([], 0n, { through: new Map(), gaps, gaps_full: true, retry_after_ms: 5_000, ...rest });

const up = (): Rig => new Rig().event({ kind: "up" }).run();
const refuseList = (rig: Rig, refusal: typeof AGAIN = NO_ROOM): Rig =>
  answerTo(rig, rig.last("list"), { refusal });
const reads = (rig: Rig): number => rig.calls("mail").length;
const save = (rig: Rig, { gap_id }: SessionMailPageGap): Rig => {
  const act = rig.given().find(({ item }) => item.kind === "gap" && item.gap.gap_id === gap_id);
  if (act === undefined) throw new Error("the gap was not given");
  return rig.event({ kind: "word", call: act.call, word: "handled" }).run();
};
const slept = (rig: Rig): readonly boolean[] =>
  rig.given().flatMap(({ item }) => (item.kind === "gap" ? [item.followsSlept === true] : []));

describe("GP2: a start whose gap finds no room", () => {
  test("is answered with a flag that starts one read, and without that flag no read goes before its list", () => {
    const rig = refuseList(up(), AGAIN);
    for (let n = 1; n <= 10; n++) refuseList(rig.advance(n * 1_000), AGAIN);
    expect(reads(rig)).toBe(0);
    refuseList(rig.advance(11_000));
    expect(reads(rig)).toBe(1);
    rig.answer("mail", full([gap(1)]));
    giveGap(rig, "not-now");
    refuseList(rig.advance(12_000), AGAIN);
    rig.advance(20_000);
    expect(reads(rig)).toBe(1);
    refuseList(rig);
    expect(reads(rig)).toBe(2);
    rig.answer("mail", full([gap(1)]));
    refuseList(rig.advance(21_000));
    rig.advance(24_999);
    expect(reads(rig)).toBe(2);
    rig.advance(25_000);
    expect(reads(rig)).toBe(3);

    const later = up();
    const before = later.last("list");
    answerTo(reconnect(later), before, { refusal: NO_ROOM });
    expect(reads(later)).toBe(0);
  });

  test("gets room by a receipt for the saved gaps alone, in the mailbox of that page, and the mail comes after the list", () => {
    const rig = refuseList(up()).answer("mail", full([gap(1), moved(2)], { mailbox_id: "m9" }));
    expect(rig.calls("receipt")).toEqual([]);
    save(rig, gap(1));
    expect(currentReceipt(rig)).toEqual({
      mailbox_id: "m9",
      log_id: "l1",
      places: new Map(),
      handled: null,
      gaps: [gapIdOf(gap(1))],
      given_again: [],
    });
    rig.answer("receipt", { mailbox_id: "m9", log_id: "l1", places: new Map() });
    save(rig, moved(2));
    expect(currentReceipt(rig).gaps).toEqual([gapIdOf(moved(2))]);
    rig.answer("receipt", { mailbox_id: "m9", log_id: "l1", places: new Map() });
    rig.advance(1_000).answer("list", STORED).advance(5_000);
    rig.answer("mail", page([copy(1)], 1n, { mailbox_id: "m9" }));
    expect(messages(rig)).toEqual(["m1"]);
    expect(rig.calls("receipt")).toHaveLength(2);
  });

  test("leaves a page for nothing that has no flag, and takes it where no list is owed", () => {
    const rig = refuseList(up()).answer("mail", page([copy(1)], 1n, { gaps: [gap(1)] }));
    expect(rig.given()).toEqual([]);
    rig.advance(1_000).answer("list", STORED).advance(10_000);
    rig.answer("mail", page([copy(1)]));
    expect(messages(rig)).toEqual(["m1"]);

    const running = new Rig().start().answer("mail", page());
    const change = { id: "x", topic: "T", kind: "follow" } as const;
    refuseList(running.event({ kind: "changes", changes: [change] }).run());
    running.answer("mail", page([copy(1)]));
    expect(messages(running)).toEqual(["m1"]);
  });
});

test("GP2: after a reconnect a flagged page comes first: its gap goes alone, and the place of the handled copy waits for an ordinary page", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  reconnect(rig.word("m1", "handled"));
  const before = rig.calls("receipt").length;
  giveGap(rig.answer("mail", full([gap(1)])), "handled");
  expect(currentReceipt(rig)).toMatchObject({ handled: null, gaps: [gapIdOf(gap(1))] });
  expect(currentReceipt(rig).places.size).toBe(0);
  rig.answer("receipt", { mailbox_id: "m1", log_id: "l1", places: new Map([[session, zero]]) });
  rig.advance(5_000);
  expect(rig.calls("receipt")).toHaveLength(before + 1);
  rig.answer("mail", page([copy(1)]));
  expect(currentReceipt(rig)).toMatchObject({ handled: { message_id: "m1" }, gaps: [] });
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
  expect(messages(rig)).toEqual(["m1"]);
});

test.each([
  ["before the sign-in is stored", () => refuseList(up()), true],
  ["on a later connection, which sends no list", () => reconnect(new Rig().start()), true],
  ["once this connection's sign-in is stored", () => new Rig().start(), false],
] as const)(
  "GP2: %s an own loss on a flagged page names the recovery accordingly, and a move never does",
  (_, rigOf, isSlept) => {
    const rig = rigOf().answer("mail", full([gap(1), moved(2), { ...gap(3), session: "older" }]));
    expect(slept(rig)).toEqual([isSlept, false, false]);
  }
);

test("GP2, FO29: in a recovery neither a page without the flag nor a flagged one ends the mark, and the ordinary page after the list does", () => {
  const at = { logId: "l1", listSeq: 10n, write: list.write };
  const host = new SessionRecord({
    changes: [],
    isNew: false,
    savedList: { at, topics: ["T"] },
  });
  const rig = host.start().answer("list", { status: "no_list", last_write: null });
  host.saveAll(rig);
  refuseList(rig).answer("mail", page([copy(1)], 1n, { gaps: [gap(1)] }));
  expect(rig.given()).toEqual([]);
  refuseList(rig.advance(1_000)).advance(10_000);
  rig.answer("mail", full([gap(1)]));
  expect(slept(rig)).toEqual([true]);
  host.saveGap(rig);
  expect(currentReceipt(rig).gaps).toEqual([gapIdOf(gap(1))]);
  ack(rig);
  expect(host.options.listWasAsked).toBe(true);
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 11n, topics: ["T"] } });
  host.saveAll(rig);
  expect(host.options.listWasAsked).toBe(true);
  rig.advance(20_000).answer("mail", page([copy(1)]));
  host.saveAll(rig);
  expect(host.options.listWasAsked).toBe(false);
  expect(messages(rig)).toEqual(["m1"]);
});

test("RD3, SU35: a flagged page moves no number and takes no replaced mailbox away, and the next one repeats no open call", () => {
  const rig = after({ [A]: { status: "taken" } });
  rig.answer("mail", pageOf({ [A]: 1 }, [mailOf(A, 1)], { retry_after_ms: 5_000 }));
  rig.advance(5_000);
  const { mailbox, others } = rig.state;
  rig.answer("mail", full([moved(1)]));
  expect(rig.state.others).toEqual(others);
  expect(rig.state.mailbox).toMatchObject({
    number: mailbox.number,
    reading: mailbox.reading,
    pagedFrom: mailbox.pagedFrom,
  });
  takesReceipt(save(rig, moved(1)));
  beat(rig.advance(10_000), names({ [A]: 2, [session]: 0 }));
  rig.answer("mail", pageOf({ [A]: 2, [session]: 0 }, [mailOf(A, 1), mailOf(A, 2)]));
  expect(shown(rig)).toEqual(["A1", "A2"]);
});

test("RD3: a flagged page that names no wait and brings nothing new comes again with growing pauses", () => {
  const rig = new Rig().start();
  for (let n = 0; n < 60; n++) {
    if (rig.state.attempts.some(({ kind }) => kind === "mail"))
      rig.answer("mail", full([gap(1)], { retry_after_ms: undefined }));
    rig.advance((n + 1) * 1_000);
  }
  expect(reads(rig)).toBeLessThanOrEqual(6);
  expect(rig.given()).toHaveLength(1);
});

test("GP2: a gap that is still open when the ordinary page comes is confirmed with the places of that page", () => {
  const rig = new Rig()
    .start()
    .answer("mail", full([gap(1)]))
    .advance(5_000);
  rig.answer("mail", page([copy(1)], 1n, { gaps: [gap(1)] })).word("m1", "handled");
  ack(rig);
  save(rig, gap(1));
  expect(currentReceipt(rig).gaps).toEqual([gapIdOf(gap(1))]);
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
});

test("GP2: the lost receipt for room goes again to the mailbox of the flagged page, also while another one is the present one", () => {
  const rig = new Rig().start();
  ack(rig.answer("mail", page()));
  beat(rig, { ...known(), mailbox_id: "m2" });
  ack(rig.answer("mail", page([], 0n, { mailbox_id: "m2" })));
  const before = rig.calls("receipt").length;
  giveGap(comes(rig, copy(1), "m1").answer("mail", full([gap(1)])), "handled");
  for (let second = 1; second <= 60; second++) rig.advance(second * 1_000);
  const sent = rig.calls("receipt").slice(before);
  expect(sent.length).toBeGreaterThan(2);
  for (const { request } of sent)
    expect(request.request).toMatchObject({ mailbox_id: "m1", gaps: [gapIdOf(gap(1))] });
});
