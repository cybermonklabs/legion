import { expect, test } from "bun:test";
import { gapIdOf, hexId } from "../../test/native/hex-id";
import {
  answer,
  ask,
  askNow,
  confirmed,
  copy,
  free,
  gap,
  gate,
  ids,
  live,
  mailOf,
  mailPage,
  numbered,
  page,
  range,
  ready,
  spot,
  take,
  wanted,
} from "../../test/native/mailbox-bench";
import {
  complete,
  cut,
  handled,
  isNext,
  isSafe,
  newMailbox,
  otherMailbox,
  outdateReads,
  place,
  reread,
  saveGap,
} from "../native/mailbox";

test("LV2: a lost copy and the one behind it come in order after the wait that the read was told", () => {
  const heard = isNext(ready(), live(copy(42)), gate).state;
  const waits = numbered(heard, [], 40, { retry_after_ms: 1000 }).state;
  expect(wanted(waits, { now: 999, isFree: true })).toBeUndefined();
  expect(wanted(waits, { now: 1000, isFree: true })).toEqual(
    expect.objectContaining({
      after: new Map([["s", 40n]]),
      reach: 42n,
    })
  );
  const next = numbered(waits, [copy(41), copy(42)], 42);
  expect(ids(next.copies)).toEqual(["m41", "m42"]);
  expect(wanted(next.state, { now: 1000, isFree: true })).toBeUndefined();
});

test("LV4: four copies that come live over a full row lead to one read once a call is free", () => {
  let state = ready();
  for (const seq of [41, 42, 43, 44]) {
    state = isNext(state, live(copy(seq)), { ...gate, isFree: false }).state;
    expect(wanted(state, { now: 0, isFree: false })).toBeUndefined();
  }
  expect(wanted(state, free)).toEqual(
    expect.objectContaining({ after: new Map([["s", 40n]]), reach: 44n })
  );
  const next = numbered(state, range(41, 44), 44);
  expect(ids(next.copies)).toEqual(["m41", "m42", "m43", "m44"]);
  expect(wanted(next.state, free)).toBeUndefined();
});

test("LV9: the copy behind one of an unknown kind goes on live", () => {
  const future = { ...copy(41), kind: "newer_format", word: "future" } as const;
  const first = isNext(ready(), { mailbox_id: "m1", copy: future }, gate);
  expect(first.kind).toBe("give");
  expect(isNext(first.state, live(copy(42)), gate).kind).toBe("give");
});

test("LV11: the message behind a live gap waits for the read that brings both", () => {
  const lost = isNext(ready(), { mailbox_id: "m1", copy: { kind: "gap", seq: 41n } }, gate).state;
  const behind = isNext(lost, live(copy(42)), gate);
  expect(behind.kind).toBe("read");
  expect(wanted(behind.state, free)).toEqual(
    expect.objectContaining({
      after: new Map([["s", 40n]]),
      reach: 42n,
    })
  );
  const next = numbered(behind.state, [copy(42)], 42, { gaps: [gap] });
  expect(next.gaps).toEqual([gap]);
  expect(ids(next.copies)).toEqual(["m42"]);
  expect(place(complete(next.state, "m42", true))).toEqual(spot(42));
});

test("LV11: a gap entry in the middle of a page is not the place while the copy behind it is open", () => {
  const next = numbered(ready(), [copy(41), copy(43)], 43, { gaps: [gap] });
  expect(ids(next.copies)).toEqual(["m41", "m43"]);
  const state = complete(next.state, "m41", true);
  expect(place(state)).toEqual(spot(41));
  expect(place(complete(state, "m43", true))).toEqual(spot(43));
});

test("LV12: a read answered other_mailbox goes again with no number at all", () => {
  const state = otherMailbox({ ...ready(), reach: 99n }, "m2");
  expect(wanted(state, { now: 0, isFree: false })).toEqual({ why: "from-place", after: new Map() });
});

test("LV13: a new connection gives what is new once, and the double of it starts no read", () => {
  const held = page(newMailbox("s"), range(38, 40), 40).state;
  const next = page(cut(held), range(38, 41), 41, new Set(["m38", "m39", "m40"]));
  expect(ids(next.copies)).toEqual(["m41"]);
  const double = isNext(next.state, live(copy(41)), { ...gate, isKnown: true });
  expect(double.kind).toBe("read");
  expect(double.state.number.seq).toBe(41n);
  expect(wanted(double.state, free)).toBeUndefined();
});

test("RD1: 250 copies come in three pages, each asked for once the one before it is given", () => {
  let state = { ...newMailbox("s"), reach: 250n };
  const reads: (bigint | undefined)[] = [];
  for (const [from, to] of [
    [1, 100],
    [101, 200],
    [201, 250],
  ] as const) {
    const asked = ask(state);
    reads.push(asked.call.after.get("s"));
    state = take(asked, mailPage(range(from, to), spot(to), { more: to < 250 })).state;
    expect(wanted(state, { ...free, hasWaiting: true })).toBeUndefined();
  }
  expect(reads).toEqual([undefined, 100n, 200n]);
  expect(wanted(state, free)).toBeUndefined();
});

test("FO6: a read from before a lost list counts for nothing, and what it was for stays owed", () => {
  const { state: asked, call } = ask({ ...ready(), reach: 41n });
  const taken = answer({ state: outdateReads(asked), call }, [copy(41)], 41);
  expect(taken.kind).toBe("stale");
  expect(taken.copies).toEqual([]);
  expect(wanted(taken.state, { now: 0, isFree: true })).toEqual(
    expect.objectContaining({
      after: call.after,
      reach: 41n,
    })
  );
});

test("RD2: a live copy during a page's wait is dropped, and one read after it brings both in order", () => {
  const waits = numbered(ready(), [], 40, { retry_after_ms: 3000 }, 1000).state;
  const first = isNext(waits, live(copy(41)), gate);
  expect(first.kind).toBe("read");
  const dropped = isNext(first.state, live(copy(42)), gate);
  expect(dropped.kind).toBe("read");
  expect(wanted(dropped.state, { now: 3999, isFree: true })).toBeUndefined();
  expect(wanted(dropped.state, { now: 4000, isFree: true })?.reach).toBe(42n);
  expect(ids(numbered(dropped.state, range(41, 42), 42).copies)).toEqual(["m41", "m42"]);
});

test("RD5: what the host puts off after a break comes with a read from the place, and nothing open comes twice", () => {
  const state = reread(cut(page(newMailbox("s"), range(1, 5), 5).state));
  expect(wanted(state, { now: 0, isFree: false })).toEqual({
    why: "from-place",
    mailbox_id: "m1",
    after: new Map(),
    reach: 5n,
  });
  const next = page(state, range(1, 5), 5, new Set(["m1", "m3", "m4", "m5"]));
  expect(ids(next.copies)).toEqual(["m2"]);
});

test("RD5: after the first page the dropped copies hold the place until the read from the place brings them", () => {
  let state = reread(complete(page(newMailbox("s"), range(1, 5), 5).state, "m1", true));
  const dropped = isNext(state, live(copy(6)), gate);
  expect(dropped.kind).toBe("read");
  expect(place(dropped.state)).toEqual(spot(1));
  state = confirmed(dropped.state, spot(1));
  expect(wanted(state, { now: 0, isFree: false })).toEqual({
    why: "from-place",
    mailbox_id: "m1",
    after: new Map(),
    reach: 6n,
  });
  const next = page(state, range(2, 6), 6);
  expect(ids(next.copies)).toEqual(["m2", "m3", "m4", "m5", "m6"]);
  expect(place(next.state)).toBeUndefined();
});

test("RD6: the copy that no server could read reaches the host once it can be read", () => {
  const state = complete(page(newMailbox("s"), [copy(9)], 9).state, "m9", true);
  expect(ids(page(cut(state), [copy(7), copy(9)], 9).copies)).toEqual(["m7"]);
});

test("RD7: the first read of a connection goes over a full row", () => {
  const state = cut(page(newMailbox("s"), range(1, 16), 16).state);
  expect(wanted(state, { now: 0, isFree: false, hasWaiting: true })).toEqual({
    why: "from-place",
    mailbox_id: "m1",
    after: new Map(),
    reach: 16n,
  });
});

test("RD9: a gap over copies that the host has open is given beside them", () => {
  const next = numbered(page(newMailbox("s"), range(5, 7), 7).state, [], 7, { gaps: [gap] });
  expect(next.gaps).toEqual([gap]);
  expect(place(complete(next.state, "m5", true))).toEqual(spot(5));
});

test("GP4: a gap is given until the host has saved it, also behind a receipt for its page's copy", () => {
  const first = numbered(ready(), [copy(42)], 42, { gaps: [gap] });
  let state = complete(first.state, "m42", true);
  expect(state.savedGaps).toEqual([]);
  expect(place(state)).toEqual(spot(42));
  state = confirmed(state, spot(42));
  expect(numbered(state, [], 42, { gaps: [gap] }).gaps).toEqual([gap]);
  expect(numbered(saveGap(state, gap), [], 42, { gaps: [gap] }).gaps).toEqual([]);
});

test("GP5: a joined gap comes after a break, and each receipt ends the one that it names", () => {
  const joined = { ...gap, gap_id: hexId("joined"), since: 9 };
  const next = take(ask(cut(saveGap(ready(), gap))), mailPage([], spot(40), { gaps: [joined] }));
  expect(next.gaps).toEqual([joined]);
  let state = confirmed(next.state, spot(40), [gap]);
  expect(state.savedGaps).toEqual([]);
  state = confirmed(saveGap(state, joined), spot(40), [joined]);
  expect(state.savedGaps).toEqual([]);
});

test("GP6: a gap of an unknown kind is given as it stands with the copies of its page", () => {
  const future = { ...gap, kind: "future_loss" };
  const next = numbered(ready(), range(41, 42), 42, { gaps: [future] });
  expect(next.gaps).toEqual([future]);
  expect(ids(next.copies)).toEqual(["m41", "m42"]);
  expect(saveGap(next.state, future).savedGaps).toEqual([gapIdOf(future)]);
});

test("NF1: one copy that cannot be read spoils neither its page nor the copies behind it", () => {
  const bad = { ...copy(42), kind: "unreadable", fault: "bad field" } as const;
  const next = numbered(ready(), [copy(41), bad, copy(43), copy(44)], 44);
  expect(next.kind).toBe("page");
  expect(ids(next.copies)).toEqual(["m41", "m42", "m43", "m44"]);
});

test("RC2: after a break neither what is open nor what was handled is given again", () => {
  let state = page(newMailbox("s"), range(1, 41), 41).state;
  for (let seq = 12; seq <= 41; seq += 1) state = complete(state, `m${seq}`, true);
  expect(place(state)).toBeUndefined();
  const next = page(cut(state), range(1, 41), 41, new Set(ids(range(1, 11))));
  expect(ids(next.copies)).toEqual([]);
  expect(place(next.state)).toBeUndefined();
});

test("RC5: a copy put off before the first page does not end the wait of the receipt", () => {
  let state = complete(page(newMailbox("s"), [copy(5), copy(6)], 6).state, "m5", true);
  state = reread(cut(state));
  expect(place(state)).toBeUndefined();
  expect(isSafe(state, [], new Map(), spot(5))).toBe(false);
  expect(isSafe(state, [], new Map(), spot(0, 0, ""))).toBe(false);
  expect(isSafe(state, [], new Map(), undefined)).toBe(false);
  expect(place(page(state, [copy(5), copy(6)], 6).state)).toEqual(spot(5));
});

test("RC6: a hidden copy that comes to light holds the place before it", () => {
  let state = page(newMailbox("s"), [copy(5), copy(7)], 7).state;
  state = complete(complete(state, "m5", true), "m7", true);
  const next = page(cut(state), range(5, 7), 7);
  expect(ids(next.copies)).toEqual(["m6"]);
  expect(place(next.state)).toEqual(spot(5));
  expect(place(complete(next.state, "m6", true))).toEqual(spot(7));
});

test("RC7: a copy whose refusal has no answer is not given again by the first page", () => {
  const state = page(newMailbox("s"), range(5, 7), 7).state;
  const next = page(cut(state), range(5, 7), 7, new Set(["m6"]));
  expect(ids(next.copies)).toEqual(["m5", "m7"]);
});

test("RC12: handled names the copy that the host handled below a refused one", () => {
  let state = page(newMailbox("s"), range(5, 6), 6).state;
  state = complete(complete(state, "m5", true), "m6", false);
  expect(handled(state)?.message_id).toBe("m5");
});

test("RI2: a copy that the new rights show reaches the host below newer handled ones", () => {
  const state = complete(page(newMailbox("s"), [copy(5), copy(7)], 7).state, "m7", true);
  expect(ids(page(cut(state), range(5, 7), 7, new Set(["m5"])).copies)).toEqual(["m6"]);
});

test("RI5: neither a page nor a live copy of a connection that was given up changes anything", () => {
  const { state: asked, call } = askNow(ready());
  const state = cut(asked);
  const late = answer({ state, call }, [copy(41)], 41);
  expect(late).toMatchObject({ kind: "stale", gaps: [], copies: [] });
  expect(mailOf(late.state)).toEqual(mailOf(state));
  expect(isNext(state, live(), gate).kind).toBe("read");
});

test("RI8: the first page under new rights takes the place of all that the old page brought", () => {
  const state = cut(page(newMailbox("s"), range(1, 4), 4).state);
  const next = page(state, [copy(1), copy(3)], 4);
  expect(ids(next.copies)).toEqual(["m1", "m3"]);
  expect(ids(next.state.passed)).toEqual(["m1", "m3"]);
});

test("LO1: another message under the number of a refused one reaches the host", () => {
  const state = otherMailbox(page(newMailbox("s"), [copy(5)], 5).state, "m2");
  const next = page(state, [copy(5, "other"), copy(9, "m5")], 9);
  expect(ids(next.copies)).toEqual(["other", "m5"]);
});

test("LO7: a live copy goes on by the first list of the restored log, whose number is lower", () => {
  const first = { ...gate, firstList: { ...gate.firstList, log_id: "l2", list_seq: 7n } };
  expect(isNext(ready(), live({ log_id: "l2", list_seq: 7n }), first).kind).toBe("give");
});

test("LO8: the place after copies of two logs names the log of its own copy", () => {
  let state = numbered(ready(), [copy(41), copy(42), copy(43, "m43", "l2")], 43, {
    through: new Map([["s", spot(43, 430, "l2")]]),
  }).state;
  state = complete(complete(state, "m41", true), "m43", true);
  expect(place(state)).toEqual(spot(41));
  expect(place(complete(state, "m42", true))).toEqual(spot(43, 430, "l2"));
});

test("HB1: an idle mailbox with three open copies asks for no read", () => {
  expect(wanted(page(newMailbox("s"), range(41, 43), 43).state, free)).toBeUndefined();
});

test("HB5: a page's named wait is clamped and lengthened from the answer's time", () => {
  for (const [retry_after_ms, random, until] of [
    [10, 0, 1100],
    [30 * 86400000, 0, 86400100],
    [4000, 0.999, 5099],
  ] as const) {
    const next = take(askNow(ready()), mailPage([], spot(40), { retry_after_ms }), {
      now: 100,
      random: () => random,
    });
    expect(wanted(next.state, { now: until - 1, isFree: true })).toBeUndefined();
    expect(wanted(next.state, { now: until, isFree: true })?.after).toEqual(new Map([["s", 40n]]));
  }
});
