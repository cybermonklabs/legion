import { describe, expect, test } from "bun:test";
import type { SessionMailPage } from "@legion/contracts/envoy-native";
import { gapIdOf, hexId } from "../../test/native/hex-id";
import {
  answer,
  ask,
  askNow,
  askUnnamed,
  confirmed,
  copy,
  gap,
  gate,
  ids,
  live,
  mailOf,
  mailPage,
  numberOf,
  page,
  ready,
  spot,
  take,
  wanted,
  withMore,
  withWait,
} from "../../test/native/mailbox-bench";
import {
  complete,
  cut,
  handled,
  isComplete,
  isNext,
  isSafe,
  type Mailbox,
  newMailbox,
  otherMailbox,
  place,
  reread,
  saveGap,
  standingPlace,
} from "../native/mailbox";

describe("the live rule", () => {
  test("LV1: consecutive live copies advance without a read", () => {
    let state = ready();
    for (const seq of [41, 42, 43]) {
      const next = isNext(state, live({ ...copy(seq), before: BigInt(seq - 1) }), gate);
      expect(next.kind).toBe("give");
      state = next.state;
    }
    expect(state.number.seq).toBe(43n);
    expect(wanted(state, { now: 0, isFree: true })).toBeUndefined();
  });
  test.each([
    ["LV2", { before: 41n }, {}, "read"],
    ["LV4", {}, { isFree: false }, "read"],
    ["LV5", {}, { hasWaiting: true }, "read"],
    ["LV8", { list_seq: 8n }, {}, "read"],
    ["LV10", { before: 0n }, {}, "read"],
    ["LO3", { log_id: "l2" }, {}, "read"],
  ] as const)(
    "%s: a failed live condition never moves the number",
    (_rule, change, options, kind) => {
      const state = ready();
      const next = isNext(state, live(change), { ...gate, ...options });
      expect(next.kind).toBe(kind);
      expect(next.state.number.seq).toBe(40n);
      expect(next.state.reach).toBe(41n);
    }
  );
  test("LV11: a live gap raises reach and never reaches the host", () => {
    const next = isNext(ready(), { mailbox_id: "m1", copy: { kind: "gap", seq: 41n } }, gate);
    expect([next.kind, next.state.number.seq, next.state.reach]).toEqual(["read", 40n, 41n]);
  });
  test("LV7, RC5: no live copy or receipt precedes the first page", () => {
    const state = cut(ready());
    expect(isNext(state, live(), gate).kind).toBe("read");
    expect(isNext(state, live({ ...copy(1), before: 0n }), gate).kind).toBe("read");
    expect(place(state)).toBeUndefined();
    expect(isSafe(state, [], new Map(), spot(0, 0, ""))).toBe(false);
    expect(isSafe(state, [], new Map(), undefined)).toBe(false);
  });
  test("RD2: more and even an expired service wait forbid live delivery until another page", () => {
    for (const state of [withMore(ready()), withWait(ready(), 0)]) {
      expect(isNext(state, live(), gate).kind).toBe("read");
    }
    expect(isNext({ ...ready(), reading: "again" }, live(), gate).kind).toBe("read");
    expect(isNext(ready(), live(), { ...gate, hasWaiting: true }).kind).toBe("read");
    expect(isNext(ready(), live(), { ...gate, firstList: undefined }).kind).toBe("read");
  });
  test("RC15: a known id advances only when the rest of the live rule holds", () => {
    const known = { ...gate, isKnown: true };
    const taken = isNext(ready(), live(), known);
    expect(taken.kind).toBe("known");
    expect(taken.state.number.seq).toBe(41n);
    const hole = isNext(ready(), live({ before: 41n, seq: 42n }), known);
    expect(hole.kind).toBe("read");
    expect(hole.state.number.seq).toBe(40n);
  });
  test("LV12: another mailbox's numbers and reach count for nothing", () => {
    const next = isNext({ ...ready(), reach: 99n }, live({ seq: 100n }, "m2"), gate);
    expect(next.kind).toBe("mailbox");
    expect(next.state.store).toBe("m2");
    expect(next.state.number.seq).toBe(0n);
    expect(next.state.reach).toBe(0n);
    expect(wanted(next.state, { now: 0, isFree: false })).toEqual({
      why: "from-place",
      after: new Map(),
    });
  });
  test("GP1: a loss not yet reported holds back no otherwise valid live copy", () => {
    expect(isNext(ready(), live(), gate).kind).toBe("give");
  });
  test("LV14: a readable mailbox and number with bad other headers raises reach without refusing", () => {
    const state = ready();
    const next = isNext(state, { mailbox_id: "m1", copy: { seq: 42n } }, gate);
    expect(next.kind).toBe("read");
    expect(next.state.number.seq).toBe(40n);
    expect(next.state.reach).toBe(42n);
  });
});

describe("reads", () => {
  test("rule 3, LV2: every numbered read carries the highest heard reach", () => {
    const state = isNext(ready(), live({ seq: 42n, before: 41n }), gate).state;
    expect(wanted(state, { now: 0, isFree: true })).toEqual({
      why: "reach",
      mailbox_id: "m1",
      after: new Map([["s", 40n]]),
      reach: 42n,
    });
    expect(wanted(state, { now: 0, isFree: false })).toBeUndefined();
    expect(wanted(state, { now: 0, isFree: true, hasWaiting: true })).toBeUndefined();
    expect(wanted(state, { now: 0, isFree: true, listDue: true })).toBeUndefined();
  });
  test("RD1, RD2: a page is drained before more is read and a named wait survives a cut", () => {
    expect(wanted(withMore(ready()), { now: 0, isFree: true, hasWaiting: true })).toBeUndefined();
    const state = cut(withWait(ready(), 3000));
    expect(wanted(state, { now: 2999, isFree: true })).toBeUndefined();
    expect(wanted(state, { now: 3000, isFree: false })).toEqual({
      why: "from-place",
      after: new Map(),
    });
  });
  test("RD5, RD7: rereading from the place bypasses a full row but keeps both pauses and the list", () => {
    const state = reread(withWait(ready(), 6000));
    expect(wanted(state, { now: 5000, isFree: false, until: 5000 })).toBeUndefined();
    expect(wanted(state, { now: 6000, isFree: false, until: 7000 })).toBeUndefined();
    expect(wanted(state, { now: 7000, isFree: false, listDue: true })).toBeUndefined();
    expect(wanted(state, { now: 7000, isFree: false })).toEqual({
      why: "from-place",
      mailbox_id: "m1",
      after: new Map(),
      reach: 40n,
    });
    expect(state.passed).toEqual(ready().passed);
  });
  test("RD3: no-progress more and a missing own through are rejected without changing state", () => {
    const state = ready();
    for (const through of [spot(40), undefined]) {
      const next = take(
        askNow(state),
        mailPage([], through, {
          through: new Map(through === undefined ? [] : [["s", through]]),
          more: through !== undefined,
        })
      );
      expect(next.kind).toBe("unreadable");
      expect(mailOf(next.state)).toEqual(mailOf(state));
    }
  });
  test("RD11: a numbered page cannot undo a live advance, while a page from the place resets the reading", () => {
    const state = isNext(ready(), live(), gate).state;
    const old = take(askNow(state), mailPage([], spot(40))).state;
    expect(old.number.seq).toBe(41n);
    expect(isNext(old, live({ ...copy(42), before: 41n }), gate).kind).toBe("give");
    expect(page(reread(state), [], 5).state.number.seq).toBe(5n);
  });
  test("rule 6: pages of an abandoned reading change nothing", () => {
    const { state: asked, call } = askNow(cut(ready()));
    const state = cut(asked);
    const next = take({ state, call }, mailPage([copy(50)], spot(50)));
    expect(next.kind).toBe("stale");
    expect(mailOf(next.state)).toEqual(mailOf(state));
  });
});

describe("the computed place", () => {
  test("RC1: all 120 answer orders stop before the first unhandled visible copy", () => {
    function orders(left: number[]): number[][] {
      return left.length === 0
        ? [[]]
        : left.flatMap((n) =>
            orders(left.filter((other) => other !== n)).map((rest) => [n, ...rest])
          );
    }
    const permutations = orders([1, 2, 3, 4, 5]);
    expect(permutations).toHaveLength(120);
    for (const order of permutations) {
      let state = page(
        newMailbox("s"),
        [1, 2, 3, 4, 5].map((n) => copy(n)),
        5
      ).state;
      const done = new Set<number>();
      for (const n of order) {
        state = complete(state, `m${n}`, true);
        done.add(n);
        let through = 0;
        while (done.has(through + 1)) through += 1;
        expect(place(state)?.seq ?? 0n).toBe(BigInt(through));
      }
    }
  });
  test("RC3, RC13, RC14: hidden tails use through, but a blocked prefix uses its own log spot", () => {
    let state = page(newMailbox("s"), [copy(5), copy(6), copy(7)], 8).state;
    state = complete(complete(state, "m5", true), "m7", true);
    expect(place(state)).toEqual(spot(5));
    expect(handled(state)).toEqual({ ...spot(7), session: "s", message_id: "m7" });
    expect(place(complete(state, "m6", true))).toEqual(spot(8));
    expect(place(page(newMailbox("s"), [], 43).state)).toEqual(spot(43));
  });
  test("RC6: a handled copy beyond the present reading never carries the place", () => {
    let state = page(newMailbox("s"), [copy(5), copy(7)], 7).state;
    state = complete(complete(state, "m5", true), "m7", true);
    state = page(cut(state), [copy(5)], 5, new Set(["m7"])).state;
    expect(place(state)).toEqual(spot(5));
    state = page(state, [copy(6), copy(7)], 7).state;
    expect(place(state)).toEqual(spot(5));
  });
  test("RD5: dropped copies still hold the place while the reading is again", () => {
    let state = page(
      newMailbox("s"),
      [1, 2, 3, 4, 5].map((n) => copy(n)),
      5
    ).state;
    state = reread(complete(state, "m1", true));
    expect(place(state)).toEqual(spot(1));
    expect(isSafe(state, [], new Map(), spot(5))).toBe(false);
  });
  test("RD9: expired open calls and pending refusals remain in a replacement reading", () => {
    let state = page(newMailbox("s"), [copy(5), copy(6), copy(7)], 7).state;
    state = page(cut(state), [], 43, new Set(["m5", "m6", "m7"])).state;
    for (const [id, expected] of [
      ["m5", 5],
      ["m6", 6],
      ["m7", 43],
    ] as const) {
      state = complete(state, id, true);
      expect(place(state)).toEqual(spot(expected));
    }
  });
  test("RC7, NF1, NF3: a refusal blocks until its answer, and refused ids never count as host handled", () => {
    let state = page(newMailbox("s"), [copy(5), copy(6), copy(7)], 7).state;
    state = complete(complete(state, "m5", true), "m7", true);
    expect(place(state)).toEqual(spot(5));
    state = complete(state, "m6", false);
    expect(place(state)).toEqual(spot(7));
    expect(
      handled(complete(page(newMailbox("s"), [copy(5), copy(6)], 6).state, "m6", false))
    ).toBeNull();
  });
  test("RC15: an id with two numbers stays done until the highest is answered and an open read ends", () => {
    let state = page(newMailbox("s"), [copy(40, "x"), copy(41), copy(45, "x")], 45).state;
    state = complete(state, "x", true);
    state = confirmed(state, spot(40));
    expect(numberOf(state, "x")).toBe(45n);
    state = complete(state, "m41", true);
    expect(place(state)).toEqual(spot(45));
    const { state: asked, call } = askNow(state);
    state = confirmed(asked, spot(45));
    expect(state.identities.get("x")?.completed).toBe("host");
    state = take({ state, call }, mailPage([copy(45, "x")], spot(45))).state;
    expect(state.passed).toEqual([spot(45)]);
    expect(state.identities.has("x")).toBe(false);
  });
  test("RD6: a previously hidden id is not treated as handled by its lower number", () => {
    let state = complete(page(newMailbox("s"), [copy(9)], 9).state, "m9", true);
    state = page(cut(state), [copy(7), copy(9)], 9).state;
    expect(place(state)).toBeUndefined();
    expect(state.identities.get("m7")?.completed).toBeUndefined();
  });
  test("LO1: another store keeps handled identities but no old copy number", () => {
    const old = complete(page(newMailbox("s"), [copy(5)], 5).state, "m5", true);
    const reset = otherMailbox(old, "m2");
    expect(reset.passed).toEqual([]);
    expect(reset.reach).toBe(0n);
    expect(isComplete(reset, "m5")).toBe(true);
    expect(numberOf(reset, "m5") ?? 0n).toBe(0n);
    const next = page(reset, [copy(2, "m5"), copy(5, "different")], 5).state;
    expect(place(next)).toEqual(spot(2));
    expect(numberOf(next, "m5")).toBe(2n);
  });
  test("LO8: mixed-log copies keep their own log identities", () => {
    let state = page(newMailbox("s"), [copy(5), copy(6), copy(7, "m7", "l2")], 7).state;
    state = complete(complete(state, "m5", true), "m7", true);
    expect(place(state)).toEqual(spot(5));
    expect(handled(state)).toEqual({ ...spot(7, 70, "l2"), session: "s", message_id: "m7" });
  });
});

describe("gaps and the independent receipt check", () => {
  test("GP1, GP3, GP5, GP6: a receipt ends the gap that it names alone, and unknown kinds survive unchanged", () => {
    let state = saveGap(ready(), gap);
    const joined = { ...gap, gap_id: hexId("joined"), since: 9, kind: "future_loss" };
    const next = take(askNow(state), mailPage([], spot(40), { gaps: [gap, joined] }));
    expect(next.gaps).toEqual([joined]);
    expect(state.savedGaps).toEqual([gapIdOf(gap)]);
    state = saveGap(state, joined);
    state = confirmed(state, spot(40), [gap]);
    expect(state.savedGaps).toEqual([gapIdOf(joined)]);
    expect(isSafe(state, [], new Map(), undefined)).toBe(true);
    expect(isSafe(cut(state), [], new Map(), undefined)).toBe(false);
  });
  test("GP1: a gap confirmed while a read was open is not taken from its late page", () => {
    const saved = saveGap(ready(), gap);
    const named = mailPage([], spot(40), { gaps: [gap] });
    const { state: asked, call } = askNow(saved);
    expect(take({ state: confirmed(asked, spot(40), [gap]), call }, named).gaps).toEqual([]);
    expect(take(askNow(confirmed(saved, spot(40), [gap])), named).gaps).toEqual([]);
  });
  test("LO1: an old store's late receipt answer cannot retire a new store's copies or gaps", () => {
    const state = saveGap(otherMailbox(ready(), "m2"), gap);
    expect(confirmed(state, spot(100), [gap])).toBe(state);
  });
  test.each([
    { what: "goes where the reading has another message at its old number", n: 5, isGoing: true },
    { what: "is held where the reading has shown nothing at its old number", n: 3, isGoing: false },
    {
      what: "is held where the reading has that message below the place",
      n: 5,
      lower: 4,
      isGoing: false,
    },
  ])(
    "rule 5: the place beside a message of before that the host still has $what",
    ({ n, lower, isGoing }) => {
      const copies = [
        ...(lower === undefined ? [] : [copy(lower, "old")]),
        copy(5),
      ];
      const state = complete(page(newMailbox("s"), copies, 5).state, "m5", true);
      const row = [{ id: "old", store: "m1", spot: spot(n) }];
      expect(isSafe(state, row, new Map(), spot(5))).toBe(isGoing);
    }
  );
  test("rule 4: all three checks reject an unsafe finished receipt", () => {
    const state = complete(page(newMailbox("s"), [copy(5), copy(6)], 6).state, "m5", true);
    expect(isSafe(state, [], new Map(), spot(5))).toBe(true);
    expect(isSafe(state, [{ id: "m5", store: "m1", spot: spot(5) }], new Map(), spot(5))).toBe(
      false
    );
    expect(isSafe(state, [], new Map([["m5", { store: "m1", spot: spot(5) }]]), spot(5))).toBe(
      false
    );
    expect(isSafe(state, [], new Map(), spot(7))).toBe(false);
    expect(isSafe(state, [], new Map(), spot(5, 999))).toBe(false);
    expect(isSafe(state, [], new Map(), spot(5, 50, "wrong"))).toBe(false);
    expect(isSafe(state, [], new Map(), spot(4))).toBe(false);
    expect(
      isSafe(
        state,
        [{ id: "old", store: "old", spot: spot(1) }],
        new Map([["old", { store: "old", spot: spot(1) }]]),
        spot(5)
      )
    ).toBe(true);
  });
});

test("LV7: a live copy before the first page keeps its reach without making that page stale", () => {
  const state = isNext(newMailbox("s"), live(), gate).state;
  expect(state.reach).toBe(41n);
  const next = answer(ask(state), [copy(41)], 41);
  expect(next.kind).toBe("page");
});

test("LO1: an identity not seen in the new store survives other answered pages", () => {
  let state = otherMailbox(complete(page(newMailbox("s"), [copy(5)], 5).state, "m5", true), "m2");
  state = page(state, [], 3).state;
  state = confirmed(state, spot(3), [], "m2");
  expect(state.identities.get("m5")?.completed).toBe("host");
  state = page(state, [copy(6, "m5")], 6).state;
  expect(place(state)).toEqual(spot(6));
});

test("RD5: the page of a read that was out when the host put off another old copy is dropped, and a new read goes", () => {
  for (const before of [reread(ready()), cut(ready())]) {
    const { state, call } = ask(before);
    const late = answer({ state: reread(state), call }, [copy(41)], 41);
    expect(late).toMatchObject({ kind: "stale", copies: [], state: { reading: before.reading } });
    expect(answer(ask(late.state), [copy(41)], 41).copies).toEqual([copy(41)]);
  }
});

test("RD12: a numbered page sent before a reset cannot finish the new reading", () => {
  let state = page(
    newMailbox("s"),
    [1, 2, 3, 4, 5].map((n) => copy(n)),
    5
  ).state;
  const { state: asked, call } = askNow(state);
  state = reread(complete(asked, "m1", true));
  const late = answer({ state, call }, [copy(6)], 6);
  expect(late).toMatchObject({ kind: "stale", copies: [], gaps: [] });
  expect(late.state).toMatchObject({ reading: "again", number: spot(5), passed: state.passed });
  expect(place(late.state)).toEqual(spot(1));
  expect(numberOf(late.state, "m6")).toBe(6n);
  const reset = page(
    late.state,
    [2, 3, 4, 5, 6].map((n) => copy(n)),
    6
  );
  expect(ids(reset.copies)).toEqual(["m2", "m3", "m4", "m5", "m6"]);
  expect(place(reset.state)).toEqual(spot(1));
});

test("RC6: an open retained copy beyond the reading cannot invent a place below itself", () => {
  let state = page(newMailbox("s"), [copy(5), copy(7)], 7).state;
  state = complete(state, "m5", true);
  state = page(cut(state), [], 6, new Set(["m7"])).state;
  expect(place(state)).toEqual(spot(6));
});

test("RD12: a wait without this mailbox's through cannot end its reset", () => {
  const next = take(
    ask(reread(ready())),
    mailPage([], undefined, { through: new Map(), retry_after_ms: 3000 })
  );
  expect(next.state.reading).toBe("again");
  expect(wanted(next.state, { now: 3000, isFree: false })?.after).toEqual(new Map());
});

test("LV3, GP1: heartbeat demand reads without requiring a new live copy", () => {
  expect(wanted({ ...ready(), reach: 42n }, { now: 0, isFree: true })?.reach).toBe(42n);
  expect(wanted(ready(), { now: 0, isFree: true, gaps: true })?.after).toEqual(
    new Map([["s", 40n]])
  );
});

test("LV9, NF5: an unknown kind and a too-large body take their next number for later interpretation", () => {
  expect(
    isNext(
      ready(),
      {
        mailbox_id: "m1",
        copy: { ...copy(41), before: 40n, kind: "newer_format", word: "future_kind" },
      },
      gate
    ).kind
  ).toBe("give");
  expect(isNext(ready(), live({ kind: "too_large" }), gate).kind).toBe("give");
});

test("rule 4: a known retained spot beyond the reading is not safe for a receipt", () => {
  let state = page(newMailbox("s"), [copy(5), copy(7)], 7).state;
  state = complete(complete(state, "m5", true), "m7", true);
  state = page(cut(state), [], 5, new Set(["m7"])).state;
  expect(isSafe(state, [], new Map(), spot(7))).toBe(false);
});

test("GP3.4: the id alone tells a gap from a saved one, whatever the page says of it", () => {
  const state = saveGap(ready(), gap);
  for (const same of [
    gap,
    { ...gap, since: 11 },
    { ...gap, last_lost: 7n },
    { ...gap, kind: "future" },
    { ...gap, mailbox_id: "m2" },
    { ...gap, open_start: true as const },
  ])
    expect(take(askNow(state), mailPage([], spot(40), { gaps: [same] })).gaps).toEqual([]);
  const again = { ...gap, gap_id: hexId("again") };
  expect(take(askNow(state), mailPage([], spot(40), { gaps: [gap, again] })).gaps).toEqual([again]);
});

test("rule 3: a reading reset retains the numbers of dropped copies as reach", () => {
  expect(reread(ready()).reach).toBe(40n);
});

test("RC2, RC15: page output omits held, done and just-confirmed ids and gives a duplicated id once", () => {
  let state = page(newMailbox("s"), [copy(1), copy(2)], 2).state;
  state = complete(state, "m1", true);
  const next = page(cut(state), [copy(1), copy(2), copy(3, "x"), copy(4, "x")], 4, new Set(["m2"]));
  expect(next.copies.map(({ message_id }) => message_id)).toEqual(["x"]);
  state = complete(complete(next.state, "m2", true), "x", true);
  const { state: asked, call } = askNow(state);
  state = confirmed(asked, spot(4));
  expect(answer({ state, call }, [copy(4, "x")], 4).copies).toEqual([]);
});

test("rule 4: an answered place says nothing until the handled prefix advances", () => {
  let state = page(newMailbox("s"), [copy(1), copy(2), copy(3)], 3).state;
  state = complete(state, "m1", true);
  expect(place(state)).toEqual(spot(1));
  state = confirmed(askNow(state).state, spot(1));
  expect(place(state)).toBeUndefined();
  state = complete(state, "m2", true);
  expect(place(state)).toEqual(spot(2));
  state = confirmed(state, spot(2));
  expect(place(state)).toBeUndefined();
  state = complete(state, "m3", true);
  expect(place(state)).toEqual(spot(3));
  state = confirmed(state, spot(3));
  expect(place(state)).toBeUndefined();
});

test("section 5: a place that went back with the session records goes out again", () => {
  let state = complete(page(newMailbox("s"), [copy(1), copy(2)], 2).state, "m1", true);
  state = confirmed(complete(state, "m2", true), spot(2));
  state = confirmed(state, spot(1));
  expect(place(state)).toEqual(spot(2));
  expect(isSafe(state, [], new Map(), place(state))).toBe(true);
  expect(place(confirmed(state, spot(2)))).toBeUndefined();
});

test("GP1: a receipt for a gap alone has a place to name, also where the answered one is right", () => {
  const read = page(newMailbox("s"), [copy(1), copy(2), copy(3)], 5).state;
  expect(standingPlace(newMailbox("s"))).toBeUndefined();
  expect(standingPlace(read)).toBeUndefined();
  let state = confirmed(complete(read, "m1", true), spot(1));
  expect(place(state)).toBeUndefined();
  expect(standingPlace(state)).toEqual(spot(1));
  expect(isSafe(state, [], new Map(), standingPlace(state))).toBe(true);
  expect(isSafe(state, [], new Map(), { ...spot(1), log_seq: 99n })).toBe(false);
  state = complete(complete(state, "m2", true), "m3", true);
  expect(standingPlace(state)).toEqual(spot(5));
  state = confirmed(state, spot(5));
  expect(place(state)).toBeUndefined();
  expect(standingPlace(state)).toEqual(spot(5));
  expect(standingPlace(cut(state))).toBeUndefined();
});

test("section 5: a first page that ends below the answered place shows that the place went back", () => {
  let state = complete(page(newMailbox("s"), [copy(1), copy(2)], 2).state, "m1", true);
  state = confirmed(complete(state, "m2", true), spot(2));
  state = page(cut(state), [], 1).state;
  expect(standingPlace(state)).toEqual(spot(1));
  expect(isSafe(state, [], new Map(), standingPlace(state))).toBe(true);
});

test("rule 11: a page that no longer counts still names the wait of the mailbox that stands", () => {
  const wait = { mailbox_id: "m2", retry_after_ms: 2000 };
  const once = ask(newMailbox("s"));
  const again = ask(once.state);
  const moved = otherMailbox(otherMailbox(again.state, "m1"), "m2");
  const answered = (state: Mailbox, change: Partial<SessionMailPage>, { call } = once) =>
    take({ state, call }, { ...mailPage([copy(1)], spot(1)), ...change });
  const late = answered(moved, wait);
  expect(late).toMatchObject({ kind: "stale", copies: [], gaps: [] });
  expect(late.state.reading).toBe("none");
  expect(wanted(late.state, { now: 1999, isFree: true })).toBeUndefined();
  expect(wanted(late.state, { now: 2000, isFree: true })).toBeDefined();
  for (const change of [{ ...wait, mailbox_id: "m1" }, { mailbox_id: "m2" }])
    expect(wanted(answered(moved, change).state, { now: 0, isFree: true })).toBeDefined();
  const shorter = answered(late.state, { ...wait, retry_after_ms: 1000 }, again).state;
  expect(wanted(shorter, { now: 1999, isFree: true })).toBeUndefined();
});

test("RC12: the highest copy that the host handled stays known when a new reading ends below it", () => {
  const read = page(newMailbox("s"), [copy(3), copy(4), copy(5)], 5).state;
  let state = cut(complete(read, "m3", true));
  state = complete(complete(state, "m4", true), "m5", true);
  state = page(state, [copy(4)], 4).state;
  expect(place(state)).toEqual(spot(4));
  expect(handled(state)?.message_id).toBe("m5");
  state = confirmed(state, spot(4));
  expect(handled(state)?.message_id).toBe("m5");
  expect(handled(otherMailbox(state, "m2"))?.message_id).toBe("m5");
});

test("RC12: the highest handled copy stays known after its receipt was answered", () => {
  let state = complete(page(newMailbox("s"), [copy(1), copy(2)], 2).state, "m1", true);
  state = confirmed(complete(state, "m2", true), spot(2));
  expect(state.passed).toEqual([spot(2)]);
  expect(handled(state)?.message_id).toBe("m2");
  state = page(cut(state), [], 1).state;
  expect(handled(state)?.message_id).toBe("m2");
});

test("RC15: a handled message that comes back under a second number counts with it", () => {
  let state = complete(page(newMailbox("s"), [copy(1, "x")], 1).state, "x", true);
  state = page(state, [copy(5, "x")], 5).state;
  expect(handled(state)?.seq).toBe(5n);
});

test("LO1: live copies from a store left in this run cannot switch the mailbox back", () => {
  let state = otherMailbox(complete(page(newMailbox("s"), [copy(5)], 5).state, "m5", true), "m2");
  state = page(state, [copy(2, "m5"), copy(3)], 3).state;
  const old = live({ seq: 6n, before: 5n });
  const late = isNext(state, old, gate);
  expect(late.kind).toBe("read");
  expect(late.state.store).toBe("m2");
  expect(late.state.reach).toBe(0n);
  const repeated = isNext(late.state, old, gate);
  expect(repeated.state).toEqual(late.state);
  const read = wanted(repeated.state, { now: 0, isFree: true });
  expect(read).toEqual({ why: "mailbox", after: new Map() });
  const sameStore = answer(ask(repeated.state), [], 3, { store: "m2" });
  expect(wanted(sameStore.state, { now: 0, isFree: true })).toBeUndefined();
  expect(late.state.number.seq).toBe(3n);
  expect(numberOf(late.state, "m5")).toBe(2n);
  const current = isNext(sameStore.state, live({ ...copy(4), before: 3n }, "m2"), gate);
  expect(current.kind).toBe("give");
  state = cut(current.state);
  const restored = answer(askUnnamed(state), [copy(6)], 6);
  expect(restored.kind).toBe("page");
  expect(restored.state.store).toBe("m1");
  expect(isNext(restored.state, live({ ...copy(7), before: 6n }), gate).kind).toBe("give");
  const previous = isNext(restored.state, live({ ...copy(4), before: 3n }, "m2"), gate);
  expect(previous.kind).toBe("read");
  expect(previous.state.store).toBe("m1");
  expect(previous.state.number).toEqual(restored.state.number);
  expect(previous.state.reach).toBe(0n);
});

test("LO1: a late word of the service about a left store asks for one read and switches nothing", () => {
  const state = page(otherMailbox(ready(), "m2"), [], 3).state;
  const late = otherMailbox(state, "m1");
  expect(late.store).toBe("m2");
  expect(late.number.seq).toBe(3n);
  expect(wanted(late, { now: 0, isFree: true })).toEqual({ why: "mailbox", after: new Map() });
  expect(otherMailbox(late, "m1")).toEqual(late);
  expect(otherMailbox(state, "m2")).toBe(state);
});

test("rule 4: a page from the place that brings an unhandled copy below the answered place counts", () => {
  let state = confirmed(page(newMailbox("s"), [], 9).state, spot(9));
  const next = page(cut(state), [copy(7)], 9);
  expect(next.copies).toEqual([copy(7)]);
  expect(place(next.state)).toBeUndefined();
  state = complete(next.state, "m7", true);
  expect(place(state)).toEqual(spot(9));
});

test("GP3: two gaps of mail that went to other sessions are told apart", () => {
  const wentTo = { ...gap, kind: "went_to", to: "s2" };
  const state = saveGap(ready(), wentTo);
  const next = page(state, [], 40);
  expect(next.gaps).toEqual([]);
  const third = { ...wentTo, gap_id: hexId("s3"), to: "s3" };
  const other = take(askNow(state), mailPage([], spot(40), { gaps: [third] }));
  expect(other.gaps).toEqual([third]);
});

test("LV14: a live copy with a bad list number or kind is read and not refused, and a bad body goes on", () => {
  const named = {
    ...copy(41),
    before: 40n,
    list_seq: 9n,
    kind: "unreadable",
    fault: "bad",
  } as const;
  const { list_seq, ...withoutList } = named;
  for (const [copy, kind, number] of [
    [{ ...withoutList, word: "message" }, "read", 40n],
    [named, "read", 40n],
    [{ ...named, word: "message" }, "give", 41n],
  ] as const) {
    const next = isNext(ready(), { mailbox_id: "m1", copy }, gate);
    expect([next.kind, next.state.number.seq]).toEqual([kind, number]);
  }
});
