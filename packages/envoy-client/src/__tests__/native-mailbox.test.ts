import { describe, expect, test } from "bun:test";
import type {
  SessionLiveCopy,
  SessionMailCopy,
  SessionMailGap,
  SessionMailPage,
  SessionMessageCopy,
} from "@legion/contracts/envoy-native";
import {
  acknowledge,
  complete,
  confirmIn,
  cut,
  handled,
  isNext,
  isSafe,
  type Mailbox,
  newMailbox,
  otherMailbox,
  outdateReads,
  place,
  type ReadCall,
  readWanted,
  reread,
  type Spot,
  saveGap,
  standingPlace,
  takePage,
} from "../native/mailbox";

const spot = (seq: number, log_seq = seq * 10, log_id = "l1"): Spot => ({
  seq: BigInt(seq),
  log_seq: BigInt(log_seq),
  log_id,
});
const copy = (seq: number, message_id = `m${seq}`, log_id = "l1"): SessionMessageCopy => ({
  ...spot(seq, seq * 10, log_id),
  session: "s",
  message_id,
  before: BigInt(seq - 1),
  list_seq: 9n,
  kind: "message",
  first_at: 0,
  publication_digest: "a".repeat(64),
  publisher: "publisher",
  mention_dedupe_keys: new Map(),
  origin_subject: "notifications.topic",
  origin_project: "PROJECT",
  body: "{}",
});
const gap: SessionMailGap = { kind: "lost", session: "s", mailbox_id: "m1", since: 10 };
const mailPage = (
  copies: readonly SessionMailCopy[] = [],
  through: Spot | undefined = spot(45),
  changes: Partial<SessionMailPage> = {}
): SessionMailPage => ({
  mailbox_id: "m1",
  log_id: "l1",
  through: new Map(through === undefined ? [] : [["s", through]]),
  copies,
  gaps: [],
  given_again: [],
  more: false,
  ...changes,
});
const ready = (): Mailbox =>
  takePage(
    newMailbox("s"),
    { version: 0, after: new Map() },
    mailPage([], spot(40)),
    new Set(),
    0,
    () => 0
  ).state;
const live = (changes: Partial<SessionMessageCopy> = {}, mailbox_id = "m1"): SessionLiveCopy => ({
  mailbox_id,
  copy: { ...copy(41), before: 40n, ...changes },
});
const gate = {
  isOwn: true,
  firstList: { log_id: "l1", list_seq: 9n },
  isFree: true,
  isKnown: false,
  hasWaiting: false,
};
function page(
  state: Mailbox,
  copies: readonly SessionMailCopy[],
  through = 45,
  keep: ReadonlySet<string> = new Set()
) {
  const hasNumber = state.reading === "stands" && state.store !== undefined;
  const from = hasNumber
    ? { mailbox_id: state.store, after: new Map([["s", state.number.seq]]) }
    : {};
  return takePage(
    state,
    { version: state.version, after: new Map(), ...from },
    mailPage(copies, spot(through), { mailbox_id: state.store ?? "m1" }),
    keep,
    0,
    () => 0
  );
}

describe("the live rule", () => {
  test("LV1: consecutive live copies advance without a read", () => {
    let state = ready();
    for (const seq of [41, 42, 43]) {
      const next = isNext(state, live({ ...copy(seq), before: BigInt(seq - 1) }), gate);
      expect(next.kind).toBe("give");
      state = next.state;
    }
    expect(state.number.seq).toBe(43n);
    expect(readWanted(state, { now: 0, isFree: true })).toBeUndefined();
  });
  test.each([
    ["LV2", { before: 41n }, {}, "read"],
    ["LV4", {}, { isFree: false }, "read"],
    ["LV5", {}, { hasWaiting: true }, "read"],
    ["LV8", { list_seq: 8n }, {}, "read"],
    ["LV10", { before: 0n }, {}, "read"],
    ["LO3", { log_id: "l2" }, {}, "list"],
    ["LV15", {}, { isOwn: false }, "drop"],
  ] as const)(
    "%s: a failed live condition never moves the number",
    (_rule, change, options, kind) => {
      const state = ready();
      const next = isNext(state, live(change), { ...gate, ...options });
      expect(next.kind).toBe(kind);
      expect(next.state.number.seq).toBe(40n);
      expect(next.state.reach).toBe(kind === "drop" ? 0n : 41n);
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
  });
  test("RD2: more and even an expired service wait forbid live delivery until another page", () => {
    for (const rest of ["more", { until: 0 }] as const) {
      expect(isNext({ ...ready(), rest }, live(), gate).kind).toBe("read");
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
    expect(readWanted(next.state, { now: 0, isFree: false })).toEqual({
      version: 1,
      after: new Map(),
    });
  });
  test("GP1: a loss not yet reported holds back no otherwise valid live copy", () => {
    expect(isNext(ready(), live(), gate).kind).toBe("give");
  });
  test("LV14: a readable mailbox and number with bad other headers raises reach without refusing", () => {
    const state = ready();
    const next = isNext(
      state,
      { mailbox_id: "m1", copy: { seq: 42n }, headers: "unreadable" },
      gate
    );
    expect(next.kind).toBe("read");
    expect(next.state.number.seq).toBe(40n);
    expect(next.state.reach).toBe(42n);
  });
});

describe("reads", () => {
  test("rule 3, LV2: every numbered read carries the highest heard reach", () => {
    const state = isNext(ready(), live({ seq: 42n, before: 41n }), gate).state;
    expect(readWanted(state, { now: 0, isFree: true })).toEqual({
      version: 0,
      mailbox_id: "m1",
      after: new Map([["s", 40n]]),
      reach: 42n,
    });
    expect(readWanted(state, { now: 0, isFree: false })).toBeUndefined();
    expect(readWanted(state, { now: 0, isFree: true, hasWaiting: true })).toBeUndefined();
    expect(readWanted(state, { now: 0, isFree: true, listDue: true })).toBeUndefined();
  });
  test("RD1, RD2: a page is drained before more is read and a named wait survives a cut", () => {
    expect(
      readWanted({ ...ready(), rest: "more" }, { now: 0, isFree: true, hasWaiting: true })
    ).toBeUndefined();
    const state = cut({ ...ready(), rest: { until: 3000 } });
    expect(readWanted(state, { now: 2999, isFree: true })).toBeUndefined();
    expect(readWanted(state, { now: 3000, isFree: false })).toEqual({
      version: 1,
      after: new Map(),
    });
  });
  test("RD5, RD7: rereading from the place bypasses a full row but keeps both pauses and the list", () => {
    const state = reread({ ...ready(), rest: { until: 6000 } });
    expect(readWanted(state, { now: 5000, isFree: false, until: 5000 })).toBeUndefined();
    expect(readWanted(state, { now: 6000, isFree: false, until: 7000 })).toBeUndefined();
    expect(readWanted(state, { now: 7000, isFree: false, listDue: true })).toBeUndefined();
    expect(readWanted(state, { now: 7000, isFree: false })).toEqual({
      version: 1,
      mailbox_id: "m1",
      after: new Map(),
      reach: 40n,
    });
    expect(state.passed).toEqual(ready().passed);
  });
  test("RD3: no-progress more and a missing own through are rejected without changing state", () => {
    const state = ready();
    for (const through of [spot(40), undefined]) {
      const next = takePage(
        state,
        { version: 0, mailbox_id: "m1", after: new Map([["s", 40n]]) },
        mailPage([], through, {
          through: new Map(through === undefined ? [] : [["s", through]]),
          more: through !== undefined,
        }),
        new Set(),
        0,
        () => 0
      );
      expect(next.kind).toBe("unreadable");
      expect(next.state).toBe(state);
    }
  });
  test("RD11: a numbered page cannot undo a live advance, while a page from the place resets the reading", () => {
    const state = isNext(ready(), live(), gate).state;
    const old = takePage(
      state,
      { version: 0, mailbox_id: "m1", after: new Map([["s", 40n]]) },
      mailPage([], spot(40)),
      new Set(),
      0,
      () => 0
    ).state;
    expect(old.number.seq).toBe(41n);
    expect(isNext(old, live({ ...copy(42), before: 41n }), gate).kind).toBe("give");
    expect(page(reread(state), [], 5).state.number.seq).toBe(5n);
  });
  test("rule 6: pages of an abandoned reading change nothing", () => {
    const state = cut(ready());
    const next = takePage(
      state,
      { version: 0, after: new Map() },
      mailPage([copy(50)], spot(50)),
      new Set(),
      0,
      () => 0
    );
    expect(next.kind).toBe("stale");
    expect(next.state).toBe(state);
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
    state = acknowledge(state, spot(40), [], false, "m1");
    expect(state.identities.get("x")?.highest).toBe(45n);
    state = complete(state, "m41", true);
    expect(place(state)).toEqual(spot(45));
    state = acknowledge(state, spot(45), [], true, "m1");
    expect(state.identities.get("x")?.completed).toBe("host");
    state = takePage(
      state,
      { version: 0, mailbox_id: "m1", after: new Map([["s", 45n]]) },
      mailPage([copy(45, "x")], spot(45)),
      new Set(),
      0,
      () => 0
    ).state;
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
    expect(reset.identities.get("m5")?.highest).toBe(0n);
    const next = page(reset, [copy(2, "m5"), copy(5, "different")], 5).state;
    expect(place(next)).toEqual(spot(2));
    expect(next.identities.get("m5")?.highest).toBe(2n);
  });
  test("LO8: mixed-log copies keep their own log identities", () => {
    let state = page(newMailbox("s"), [copy(5), copy(6), copy(7, "m7", "l2")], 7).state;
    state = complete(complete(state, "m5", true), "m7", true);
    expect(place(state)).toEqual(spot(5));
    expect(handled(state)).toEqual({ ...spot(7, 70, "l2"), session: "s", message_id: "m7" });
  });
});

describe("gaps and the independent receipt check", () => {
  test("GP1, GP3, GP5, GP6: the whole gap name matters, and unknown kinds survive unchanged", () => {
    let state = saveGap(ready(), gap);
    const joined = { ...gap, since: 9, kind: "future_loss" };
    const next = takePage(
      state,
      { version: 0, mailbox_id: "m1", after: new Map([["s", 40n]]) },
      mailPage([], spot(40), { gaps: [gap, joined] }),
      new Set(),
      0,
      () => 0
    );
    expect(next.gaps).toEqual([joined]);
    expect(state.savedGaps).toEqual([gap]);
    state = saveGap(state, joined);
    state = acknowledge(state, spot(40), [gap], false, "m1");
    expect(state.savedGaps).toEqual([joined]);
    expect(isSafe(state, [], new Map(), undefined)).toBe(true);
    expect(isSafe(cut(state), [], new Map(), undefined)).toBe(false);
  });
  test("GP1: a gap confirmed while a read was open is not taken from its late page", () => {
    const state = acknowledge(saveGap(ready(), gap), spot(40), [gap], true, "m1");
    const read = { version: 0, mailbox_id: "m1", after: new Map([["s", 40n]]) };
    const named = mailPage([], spot(40), { gaps: [gap] });
    const take = (after: ReadCall) => takePage(state, after, named, new Set(), 0, () => 0).gaps;
    expect(take(confirmIn(read, [gap]))).toEqual([]);
    expect(take(read)).toEqual([gap]);
  });
  test("LO1: an old store's late receipt answer cannot retire a new store's copies or gaps", () => {
    const state = saveGap(otherMailbox(ready(), "m2"), gap);
    expect(acknowledge(state, spot(100), [gap], false, "m1")).toBe(state);
  });
  test("rule 4: all three checks reject an unsafe finished receipt", () => {
    const state = complete(page(newMailbox("s"), [copy(5), copy(6)], 6).state, "m5", true);
    expect(isSafe(state, [], new Map(), spot(5))).toBe(true);
    expect(isSafe(state, [{ store: "m1", spot: spot(5) }], new Map(), spot(5))).toBe(false);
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
        [{ store: "old", spot: spot(1) }],
        new Map([["old", { store: "old", spot: spot(1) }]]),
        spot(5)
      )
    ).toBe(true);
  });
});

test("LV7: a live copy before the first page keeps its reach without making that page stale", () => {
  const state = isNext(newMailbox("s"), live(), gate).state;
  expect(state.reach).toBe(41n);
  const next = takePage(
    state,
    { version: 0, after: new Map() },
    mailPage([copy(41)], spot(41)),
    new Set(),
    0,
    () => 0
  );
  expect(next.kind).toBe("page");
});

test("LO1: an identity not seen in the new store survives other answered pages", () => {
  let state = otherMailbox(complete(page(newMailbox("s"), [copy(5)], 5).state, "m5", true), "m2");
  state = page(state, [], 3).state;
  state = acknowledge(state, spot(3), [], false, "m2");
  expect(state.identities.get("m5")?.completed).toBe("host");
  state = page(state, [copy(6, "m5")], 6).state;
  expect(place(state)).toEqual(spot(6));
});

test("RD7: another put-off before the reread page cannot invalidate the read", () => {
  const state = reread(ready());
  expect(reread(state).version).toBe(state.version);
  expect(reread(cut(state)).reading).toBe("none");
});

test("RD12: a numbered page sent before a reset cannot finish the new reading", () => {
  let state = page(
    newMailbox("s"),
    [1, 2, 3, 4, 5].map((n) => copy(n)),
    5
  ).state;
  const old = { version: state.version, mailbox_id: "m1", after: new Map([["s", 5n]]) };
  state = reread(complete(state, "m1", true));
  const late = takePage(state, old, mailPage([copy(6)], spot(6)), new Set(), 0, () => 0);
  expect(late.kind).toBe("stale");
  expect(late.state).toBe(state);
  expect(place(late.state)).toEqual(spot(1));
  const reset = page(
    late.state,
    [2, 3, 4, 5, 6].map((n) => copy(n)),
    6
  );
  expect(reset.state.passed.map(({ message_id }) => message_id)).toEqual([
    "m2",
    "m3",
    "m4",
    "m5",
    "m6",
  ]);
});

test("RC6: an open retained copy beyond the reading cannot invent a place below itself", () => {
  let state = page(newMailbox("s"), [copy(5), copy(7)], 7).state;
  state = complete(state, "m5", true);
  state = page(cut(state), [], 6, new Set(["m7"])).state;
  expect(place(state)).toEqual(spot(6));
});

test("RD12: a wait without this mailbox's through cannot end its reset", () => {
  const state = reread(ready());
  const next = takePage(
    state,
    { version: state.version, after: new Map() },
    mailPage([], undefined, { through: new Map(), retry_after_ms: 3000 }),
    new Set(),
    0,
    () => 0
  );
  expect(next.state.reading).toBe("again");
  expect(readWanted(next.state, { now: 3000, isFree: false })?.after).toEqual(new Map());
});

test("LV3, GP1: heartbeat demand reads without requiring a new live copy", () => {
  expect(readWanted({ ...ready(), reach: 42n }, { now: 0, isFree: true })?.reach).toBe(42n);
  expect(readWanted(ready(), { now: 0, isFree: true, gaps: true })?.after).toEqual(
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

test("GP3: every field of a gap's whole name distinguishes it from a saved gap", () => {
  const state = saveGap(ready(), gap);
  for (const different of [
    { ...gap, since: 11 },
    { ...gap, last_lost: 7n },
    { ...gap, kind: "future" },
    { ...gap, session: "other" },
    { ...gap, mailbox_id: "m2" },
  ]) {
    const next = takePage(
      state,
      { version: state.version, mailbox_id: "m1", after: new Map([["s", 40n]]) },
      mailPage([], spot(40), { gaps: [different] }),
      new Set(),
      0,
      () => 0
    );
    expect(next.gaps).toEqual([different]);
  }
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
  const confirmed = acknowledge(state, spot(4), [], true, "m1");
  expect(
    takePage(
      confirmed,
      { version: confirmed.version, mailbox_id: "m1", after: new Map([["s", 4n]]) },
      mailPage([copy(4, "x")], spot(4)),
      new Set(),
      0,
      () => 0
    ).copies
  ).toEqual([]);
});

test("rule 4: an answered place says nothing until the handled prefix advances", () => {
  let state = page(newMailbox("s"), [copy(1), copy(2), copy(3)], 3).state;
  state = complete(state, "m1", true);
  expect(place(state)).toEqual(spot(1));
  state = acknowledge(state, spot(1), [], true, "m1");
  expect(place(state)).toBeUndefined();
  state = complete(state, "m2", true);
  expect(place(state)).toEqual(spot(2));
  state = acknowledge(state, spot(2), [], false, "m1");
  expect(place(state)).toBeUndefined();
  state = complete(state, "m3", true);
  expect(place(state)).toEqual(spot(3));
  state = acknowledge(state, spot(3), [], false, "m1");
  expect(place(state)).toBeUndefined();
});

test("section 5: a place that went back with the session records goes out again", () => {
  let state = complete(page(newMailbox("s"), [copy(1), copy(2)], 2).state, "m1", true);
  state = acknowledge(complete(state, "m2", true), spot(2), [], false, "m1");
  state = acknowledge(state, spot(1), [], false, "m1");
  expect(place(state)).toEqual(spot(2));
  expect(isSafe(state, [], new Map(), place(state))).toBe(true);
  expect(place(acknowledge(state, spot(2), [], false, "m1"))).toBeUndefined();
});

test("GP1: a receipt for a gap alone has a place to name, also where the answered one is right", () => {
  const read = page(newMailbox("s"), [copy(1), copy(2), copy(3)], 5).state;
  expect(standingPlace(newMailbox("s"))).toBeUndefined();
  expect(standingPlace(read)).toBeUndefined();
  let state = acknowledge(complete(read, "m1", true), spot(1), [], false, "m1");
  expect(place(state)).toBeUndefined();
  expect(standingPlace(state)).toEqual(spot(1));
  expect(isSafe(state, [], new Map(), standingPlace(state))).toBe(true);
  expect(isSafe(state, [], new Map(), { ...spot(1), log_seq: 99n })).toBe(false);
  state = complete(complete(state, "m2", true), "m3", true);
  expect(standingPlace(state)).toEqual(spot(5));
  state = acknowledge(state, spot(5), [], false, "m1");
  expect(place(state)).toBeUndefined();
  expect(standingPlace(state)).toEqual(spot(5));
  expect(standingPlace(cut(state))).toBeUndefined();
});

test("section 5: a first page that ends below the answered place shows that the place went back", () => {
  let state = complete(page(newMailbox("s"), [copy(1), copy(2)], 2).state, "m1", true);
  state = acknowledge(complete(state, "m2", true), spot(2), [], false, "m1");
  state = page(cut(state), [], 1).state;
  expect(standingPlace(state)).toEqual(spot(1));
  expect(isSafe(state, [], new Map(), standingPlace(state))).toBe(true);
});

test("rule 11: a page that no longer counts still names the wait of the mailbox that stands", () => {
  const wait = { mailbox_id: "m2", retry_after_ms: 2000 };
  const asked = readWanted(newMailbox("s"), { now: 0, isFree: true }) as ReadCall;
  const moved = otherMailbox(otherMailbox(newMailbox("s"), "m1"), "m2");
  const answered = (state: Mailbox, change: Partial<SessionMailPage>) =>
    takePage(state, asked, { ...mailPage([copy(1)], spot(1)), ...change }, new Set(), 0, () => 0);
  const late = answered(moved, wait);
  expect(late).toMatchObject({ kind: "stale", copies: [], gaps: [] });
  expect(late.state.reading).toBe("none");
  expect(readWanted(late.state, { now: 1999, isFree: true })).toBeUndefined();
  expect(readWanted(late.state, { now: 2000, isFree: true })).toBeDefined();
  expect(answered(moved, { ...wait, mailbox_id: "m1" }).state).toBe(moved);
  expect(answered(moved, { mailbox_id: "m2" }).state).toBe(moved);
  expect(answered(late.state, { ...wait, retry_after_ms: 1000 }).state).toBe(late.state);
});

test("RC12: the highest copy that the host handled stays known when a new reading ends below it", () => {
  const read = page(newMailbox("s"), [copy(3), copy(4), copy(5)], 5).state;
  let state = cut(complete(read, "m3", true));
  state = complete(complete(state, "m4", true), "m5", true);
  state = page(state, [copy(4)], 4).state;
  expect(place(state)).toEqual(spot(4));
  expect(handled(state)?.message_id).toBe("m5");
  state = acknowledge(state, spot(4), [], false, "m1");
  expect(handled(state)?.message_id).toBe("m5");
  expect(handled(otherMailbox(state, "m2"))).toBeNull();
});

test("RC12: the highest handled copy stays known after its receipt was answered", () => {
  let state = complete(page(newMailbox("s"), [copy(1), copy(2)], 2).state, "m1", true);
  state = acknowledge(complete(state, "m2", true), spot(2), [], false, "m1");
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
  expect(repeated.state).toBe(late.state);
  const read = readWanted(repeated.state, { now: 0, isFree: true });
  expect(read).toEqual({ version: repeated.state.version, otherStore: "m1", after: new Map() });
  if (read === undefined) throw new Error("no read is due");
  const sameStore = takePage(
    repeated.state,
    read,
    mailPage([], spot(3), { mailbox_id: "m2" }),
    new Set(),
    0,
    () => 0
  );
  expect(readWanted(sameStore.state, { now: 0, isFree: true })).toBeUndefined();
  expect(late.state.number.seq).toBe(3n);
  expect(late.state.identities.get("m5")?.highest).toBe(2n);
  const current = isNext(sameStore.state, live({ ...copy(4), before: 3n }, "m2"), gate);
  expect(current.kind).toBe("give");
  state = cut(current.state);
  const restored = takePage(
    state,
    { version: state.version, after: new Map() },
    mailPage([copy(6)], spot(6)),
    new Set(),
    0,
    () => 0
  );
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
  expect(readWanted(late, { now: 0, isFree: true })).toEqual({
    version: 1,
    otherStore: "m1",
    after: new Map(),
  });
  expect(otherMailbox(late, "m1")).toBe(late);
  expect(otherMailbox(state, "m2")).toBe(state);
});

test("rule 4: a page from the place that brings an unhandled copy below the answered place counts", () => {
  let state = acknowledge(page(newMailbox("s"), [], 9).state, spot(9), [], false, "m1");
  const next = page(cut(state), [copy(7)], 9);
  expect(next.copies).toEqual([copy(7)]);
  expect(place(next.state)).toBeUndefined();
  state = complete(next.state, "m7", true);
  expect(place(state)).toEqual(spot(9));
});

test("GP3: the session that got the mail is a part of a gap's name", () => {
  const wentTo = { ...gap, kind: "went_to", to: "s2" };
  const state = saveGap(ready(), wentTo);
  const next = page(state, [], 40);
  expect(next.gaps).toEqual([]);
  const other = takePage(
    state,
    { version: state.version, mailbox_id: "m1", after: new Map([["s", 40n]]) },
    mailPage([], spot(40), { gaps: [{ ...wentTo, to: "s3" }] }),
    new Set(),
    0,
    () => 0
  );
  expect(other.gaps).toEqual([{ ...wentTo, to: "s3" }]);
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

function numbered(
  state: Mailbox,
  copies: readonly SessionMailCopy[],
  through: number,
  changes: Partial<SessionMailPage> = {},
  now = 0
) {
  return takePage(
    state,
    {
      version: state.version,
      mailbox_id: state.store,
      after: new Map([["s", state.number.seq]]),
    },
    mailPage(copies, spot(through), { mailbox_id: state.store ?? "m1", ...changes }),
    new Set(),
    now,
    () => 0
  );
}
const range = (from: number, to: number) =>
  Array.from({ length: to - from + 1 }, (_, at) => copy(from + at));
const ids = (copies: readonly { readonly message_id?: string }[]) =>
  copies.flatMap(({ message_id }) => message_id ?? []);
const free = { now: 0, isFree: true };

test("LV2: a lost copy and the one behind it come in order after the wait that the read was told", () => {
  const heard = isNext(ready(), live(copy(42)), gate).state;
  const waits = numbered(heard, [], 40, { retry_after_ms: 1000 }).state;
  expect(readWanted(waits, { now: 999, isFree: true })).toBeUndefined();
  expect(readWanted(waits, { now: 1000, isFree: true })).toEqual(
    expect.objectContaining({
      after: new Map([["s", 40n]]),
      reach: 42n,
    })
  );
  const next = numbered(waits, [copy(41), copy(42)], 42);
  expect(ids(next.copies)).toEqual(["m41", "m42"]);
  expect(readWanted(next.state, { now: 1000, isFree: true })).toBeUndefined();
});

test("LV4: four copies that come live over a full row lead to one read once a call is free", () => {
  let state = ready();
  for (const seq of [41, 42, 43, 44]) {
    state = isNext(state, live(copy(seq)), { ...gate, isFree: false }).state;
    expect(readWanted(state, { now: 0, isFree: false })).toBeUndefined();
  }
  expect(readWanted(state, free)).toEqual(
    expect.objectContaining({ after: new Map([["s", 40n]]), reach: 44n })
  );
  const next = numbered(state, range(41, 44), 44);
  expect(ids(next.copies)).toEqual(["m41", "m42", "m43", "m44"]);
  expect(readWanted(next.state, free)).toBeUndefined();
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
  expect(readWanted(behind.state, free)).toEqual(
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

test("LV12: a read answered other_mailbox goes again with no number at all", () => {
  const state = otherMailbox({ ...ready(), reach: 99n }, "m2");
  expect(readWanted(state, { now: 0, isFree: false })).toEqual({ version: 1, after: new Map() });
});

test("LV13: a new connection gives what is new once, and the double of it starts no read", () => {
  const held = page(newMailbox("s"), range(38, 40), 40).state;
  const next = page(cut(held), range(38, 41), 41, new Set(["m38", "m39", "m40"]));
  expect(ids(next.copies)).toEqual(["m41"]);
  const double = isNext(next.state, live(copy(41)), { ...gate, isKnown: true });
  expect(double.kind).toBe("read");
  expect(double.state.number.seq).toBe(41n);
  expect(readWanted(double.state, free)).toBeUndefined();
});

test("RD1: 250 copies come in three pages, each asked for once the one before it is given", () => {
  let state = { ...newMailbox("s"), reach: 250n };
  const reads: (bigint | undefined)[] = [];
  for (const [from, to] of [
    [1, 100],
    [101, 200],
    [201, 250],
  ] as const) {
    const read = readWanted(state, free);
    if (read === undefined) throw new Error("no read is due");
    reads.push(read.after.get("s"));
    state = takePage(
      state,
      read,
      mailPage(range(from, to), spot(to), { more: to < 250 }),
      new Set(),
      0,
      () => 0
    ).state;
    expect(readWanted(state, { ...free, hasWaiting: true })).toBeUndefined();
  }
  expect(reads).toEqual([undefined, 100n, 200n]);
  expect(readWanted(state, free)).toBeUndefined();
});

test("FO6: a read from before a lost list counts for nothing, and what it was for stays owed", () => {
  const owed = { ...ready(), reach: 41n };
  const read = readWanted(owed, { now: 0, isFree: true });
  if (read === undefined) throw new Error("no read is due");
  const state = outdateReads(owed);
  const taken = takePage(state, read, mailPage([copy(41)], spot(41)), new Set(), 0, () => 0);
  expect(taken.kind).toBe("stale");
  expect(taken.copies).toEqual([]);
  expect(readWanted(taken.state, { now: 0, isFree: true })).toMatchObject({
    after: read.after,
    reach: 41n,
  });
});

test("RD2: a live copy during a page's wait is dropped, and one read after it brings both in order", () => {
  const waits = numbered(ready(), [], 40, { retry_after_ms: 3000 }, 1000).state;
  const first = isNext(waits, live(copy(41)), gate);
  expect(first.kind).toBe("read");
  const dropped = isNext(first.state, live(copy(42)), gate);
  expect(dropped.kind).toBe("read");
  expect(readWanted(dropped.state, { now: 3999, isFree: true })).toBeUndefined();
  expect(readWanted(dropped.state, { now: 4000, isFree: true })?.reach).toBe(42n);
  expect(ids(numbered(dropped.state, range(41, 42), 42).copies)).toEqual(["m41", "m42"]);
});

test("RD5: what the host puts off after a break comes with a read from the place, and nothing open comes twice", () => {
  const state = reread(cut(page(newMailbox("s"), range(1, 5), 5).state));
  expect(readWanted(state, { now: 0, isFree: false })).toEqual({
    version: 1,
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
  state = acknowledge(dropped.state, spot(1), [], false, "m1");
  expect(readWanted(state, { now: 0, isFree: false })).toEqual({
    version: 1,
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
  expect(readWanted(state, { now: 0, isFree: false, hasWaiting: true })).toEqual({
    version: 1,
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
  state = acknowledge(state, spot(42), [], false, "m1");
  expect(numbered(state, [], 42, { gaps: [gap] }).gaps).toEqual([gap]);
  expect(numbered(saveGap(state, gap), [], 42, { gaps: [gap] }).gaps).toEqual([]);
});

test("GP5: a joined gap comes after a break, and each receipt ends the one that it names", () => {
  const joined = { ...gap, since: 9 };
  const next = takePage(
    cut(saveGap(ready(), gap)),
    { version: 1, after: new Map() },
    mailPage([], spot(40), { gaps: [joined] }),
    new Set(),
    0,
    () => 0
  );
  expect(next.gaps).toEqual([joined]);
  let state = acknowledge(next.state, spot(40), [gap], false, "m1");
  expect(state.savedGaps).toEqual([]);
  state = acknowledge(saveGap(state, joined), spot(40), [joined], false, "m1");
  expect(state.savedGaps).toEqual([]);
});

test("GP6: a gap of an unknown kind is given as it stands with the copies of its page", () => {
  const future = { ...gap, kind: "future_loss" };
  const next = numbered(ready(), range(41, 42), 42, { gaps: [future] });
  expect(next.gaps).toEqual([future]);
  expect(ids(next.copies)).toEqual(["m41", "m42"]);
  expect(saveGap(next.state, future).savedGaps).toEqual([future]);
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
  const state = cut(ready());
  const late = takePage(
    state,
    { version: 0, mailbox_id: "m1", after: new Map([["s", 40n]]) },
    mailPage([copy(41)], spot(41)),
    new Set(),
    0,
    () => 0
  );
  expect(late).toEqual({ kind: "stale", state, gaps: [], copies: [] });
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
  const first = { ...gate, firstList: { log_id: "l2", list_seq: 7n } };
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
  expect(readWanted(page(newMailbox("s"), range(41, 43), 43).state, free)).toBeUndefined();
});

test("HB5: a page's named wait is clamped and lengthened from the answer's time", () => {
  for (const [retry_after_ms, random, until] of [
    [10, 0, 1100],
    [30 * 86400000, 0, 86400100],
    [4000, 0.999, 5099],
  ] as const) {
    const next = takePage(
      ready(),
      { version: 0, mailbox_id: "m1", after: new Map([["s", 40n]]) },
      mailPage([], spot(40), { retry_after_ms }),
      new Set(),
      100,
      () => random
    );
    expect(readWanted(next.state, { now: until - 1, isFree: true })).toBeUndefined();
    expect(readWanted(next.state, { now: until, isFree: true })?.after).toEqual(
      new Map([["s", 40n]])
    );
  }
});
