import { describe, expect, test } from "bun:test";
import type {
  SessionCopyId,
  SessionMailCopy,
  SessionMailGap,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import {
  acknowledge,
  complete,
  newMailbox as createMailbox,
  cut,
  handled,
  isSafe,
  type Mailbox,
  otherMailbox,
  place,
  reread,
  type Spot,
  saveGap,
  takePage as takeContractPage,
  isNext as takeLive,
  readWanted as wanted,
} from "../native/mailbox";

const spot = (seq: number, log_seq = seq * 10, log_id = "l1"): Spot => ({
  seq: BigInt(seq),
  log_seq: BigInt(log_seq),
  log_id,
});
type Copy = SessionCopyId;
type SessionGap = SessionMailGap;
const copy = (seq: number, id = `m${seq}`, log_id = "l1"): Copy => ({
  ...spot(seq, seq * 10, log_id),
  session: "s",
  message_id: id,
});
const gap: SessionGap = { kind: "lost", session: "s", mailbox_id: "m1", since: 10 };
const newMailbox = () => createMailbox("s");
const mail = (
  copy: Copy,
  kind = "message",
  before = copy.seq - 1n,
  list_seq = 9n
): SessionMailCopy =>
  ({
    ...copy,
    before,
    list_seq,
    first_at: 0,
    publication_digest: "a".repeat(64),
    publisher: "publisher",
    mention_dedupe_keys: new Map(),
    origin_subject: "notifications.topic",
    origin_project: "project",
    body: "{}",
    ...(kind === "message" || kind === "too_large"
      ? { kind }
      : { kind: "newer_format", word: kind }),
  }) as SessionMailCopy;
interface LiveCopy extends Copy {
  readonly own: boolean;
  readonly mailbox_id: string;
  readonly before: bigint;
  readonly list_seq: bigint;
  readonly kind: string;
}
function isNext(
  state: Mailbox,
  live: LiveCopy | { own: boolean; mailbox_id: string; seq: bigint; headers: "unreadable" },
  gate: {
    firstList: { log_id: string; list_seq: bigint } | undefined;
    isFree: boolean;
    isKnown: boolean;
    hasWaiting: boolean;
  }
) {
  const value =
    "headers" in live
      ? { mailbox_id: live.mailbox_id, copy: { seq: live.seq }, headers: live.headers }
      : {
          mailbox_id: live.mailbox_id,
          copy:
            live.kind === "gap"
              ? { kind: "gap" as const, seq: live.seq }
              : mail(live, live.kind, live.before, live.list_seq),
        };
  return takeLive(state, value, { ...gate, isOwn: live.own });
}
function takePage(
  state: Mailbox,
  after: { version: number; store?: string; after?: bigint; reach?: bigint; otherStore?: string },
  page: {
    mailbox_id: string;
    through: SessionPlace | undefined;
    copies: readonly Copy[];
    gaps: readonly SessionMailGap[];
    more: boolean;
    until?: number;
  },
  keep: ReadonlySet<string>
) {
  return takeContractPage(
    state,
    {
      version: after.version,
      mailbox_id: after.store,
      after: new Map(after.after === undefined ? [] : [["s", after.after]]),
      reach: after.reach,
      otherStore: after.otherStore,
    },
    {
      ...page,
      log_id: "l1",
      through: new Map(page.through === undefined ? [] : [["s", page.through]]),
      copies: page.copies.map((copy) => mail(copy)),
      given_again: [],
      retry_after_ms: page.until,
    },
    keep,
    0,
    () => 0
  );
}
function readWanted(state: Mailbox, options: Parameters<typeof wanted>[1]) {
  const read = wanted(state, options);
  if (read === undefined) return undefined;
  const after = read.after.get("s");
  return {
    version: read.version,
    ...(read.mailbox_id === undefined ? {} : { store: read.mailbox_id }),
    ...(after === undefined ? {} : { after }),
    ...(read.reach === undefined ? {} : { reach: read.reach }),
    ...(read.otherStore === undefined ? {} : { otherStore: read.otherStore }),
  };
}
const ready = (): Mailbox =>
  takePage(
    newMailbox(),
    { version: 0 },
    {
      mailbox_id: "m1",
      through: spot(40),
      copies: [],
      gaps: [],
      more: false,
    },
    new Set()
  ).state;
const live = (change: Partial<LiveCopy> = {}): LiveCopy => ({
  ...copy(41),
  mailbox_id: "m1",
  own: true,
  before: 40n,
  list_seq: 9n,
  kind: "message",
  ...change,
});
const gate = {
  firstList: { log_id: "l1", list_seq: 9n },
  isFree: true,
  isKnown: false,
  hasWaiting: false,
};
function page(
  state: Mailbox,
  copies: readonly Copy[],
  through = 45,
  keep: ReadonlySet<string> = new Set()
) {
  return takePage(
    state,
    { version: state.version },
    {
      mailbox_id: state.store ?? "m1",
      through: spot(through),
      copies,
      gaps: [],
      more: false,
    },
    keep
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
    ["LV11", { kind: "gap" }, {}, "read"],
    ["LO3", { log_id: "l2" }, {}, "list"],
    ["LV15", { own: false }, {}, "drop"],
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
  test("LV7, RC5: no live copy or receipt precedes the first page", () => {
    const state = cut(ready());
    expect(isNext(state, live(), gate).kind).toBe("read");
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
    const next = isNext({ ...ready(), reach: 99n }, live({ mailbox_id: "m2", seq: 100n }), gate);
    expect(next.kind).toBe("mailbox");
    expect(next.state.store).toBe("m2");
    expect(next.state.number.seq).toBe(0n);
    expect(next.state.reach).toBe(0n);
    expect(readWanted(next.state, { now: 0, isFree: false })).toEqual({ version: 1 });
  });
  test("GP1: a loss not yet reported holds back no otherwise valid live copy", () => {
    expect(isNext(ready(), live(), gate).kind).toBe("give");
  });
  test("LV14: a readable mailbox and number with bad other headers raises reach without refusing", () => {
    const state = ready();
    const next = isNext(
      state,
      { own: true, mailbox_id: "m1", seq: 42n, headers: "unreadable" },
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
      store: "m1",
      after: 40n,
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
    expect(readWanted(state, { now: 3000, isFree: false })).toEqual({ version: 1 });
  });
  test("RD5, RD7: rereading from the place bypasses a full row but keeps both pauses and the list", () => {
    const state = reread({ ...ready(), rest: { until: 6000 } });
    expect(readWanted(state, { now: 5000, isFree: false, until: 5000 })).toBeUndefined();
    expect(readWanted(state, { now: 6000, isFree: false, until: 7000 })).toBeUndefined();
    expect(readWanted(state, { now: 7000, isFree: false, listDue: true })).toBeUndefined();
    expect(readWanted(state, { now: 7000, isFree: false })).toEqual({
      version: 1,
      store: "m1",
      reach: 40n,
    });
    expect(state.copies).toEqual(ready().copies);
  });
  test("RD3: no-progress more and a missing own through are rejected without changing state", () => {
    const state = ready();
    for (const through of [spot(40), undefined]) {
      const next = takePage(
        state,
        { version: 0, store: "m1", after: 40n },
        {
          mailbox_id: "m1",
          through,
          copies: [],
          gaps: [],
          more: through !== undefined,
        },
        new Set()
      );
      expect(next.kind).toBe("unreadable");
      expect(next.state).toBe(state);
    }
  });
  test("RD11: a numbered page cannot undo a live advance, while a page from the place resets the reading", () => {
    const state = isNext(ready(), live(), gate).state;
    const old = takePage(
      state,
      { version: 0, store: "m1", after: 40n },
      {
        mailbox_id: "m1",
        through: spot(40),
        copies: [],
        gaps: [],
        more: false,
      },
      new Set()
    ).state;
    expect(old.number.seq).toBe(41n);
    expect(isNext(old, live({ ...copy(42), before: 41n }), gate).kind).toBe("give");
    expect(page(state, [], 5).state.number.seq).toBe(5n);
  });
  test("rule 6: pages of an abandoned reading change nothing", () => {
    const state = cut(ready());
    const next = takePage(
      state,
      { version: 0 },
      { mailbox_id: "m1", through: spot(50), copies: [copy(50)], gaps: [], more: false },
      new Set()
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
        newMailbox(),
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
    let state = page(newMailbox(), [copy(5), copy(6), copy(7)], 8).state;
    state = complete(complete(state, "m5", true), "m7", true);
    expect(place(state)).toEqual(spot(5));
    expect(handled(state, "l1")).toEqual(copy(7));
    expect(place(complete(state, "m6", true))).toEqual(spot(8));
    expect(place(page(newMailbox(), [], 43).state)).toEqual(spot(43));
  });
  test("RC6: a handled copy beyond the present reading never carries the place", () => {
    let state = page(newMailbox(), [copy(5), copy(7)], 7).state;
    state = complete(complete(state, "m5", true), "m7", true);
    state = page(cut(state), [copy(5)], 5, new Set(["m7"])).state;
    expect(place(state)).toEqual(spot(5));
    state = page(state, [copy(6), copy(7)], 7).state;
    expect(place(state)).toBeUndefined();
  });
  test("RD5: dropped copies still hold the place while the reading is again", () => {
    let state = page(
      newMailbox(),
      [1, 2, 3, 4, 5].map((n) => copy(n)),
      5
    ).state;
    state = reread(complete(state, "m1", true));
    expect(place(state)).toEqual(spot(1));
    expect(isSafe(state, [], new Map(), spot(5))).toBe(false);
  });
  test("RD9: expired open calls and pending refusals remain in a replacement reading", () => {
    let state = page(newMailbox(), [copy(5), copy(6), copy(7)], 7).state;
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
    let state = page(newMailbox(), [copy(5), copy(6), copy(7)], 7).state;
    state = complete(complete(state, "m5", true), "m7", true);
    expect(place(state)).toEqual(spot(5));
    state = complete(state, "m6", false);
    expect(place(state)).toEqual(spot(7));
    expect(
      handled(complete(page(newMailbox(), [copy(5), copy(6)], 6).state, "m6", false), "l1")
    ).toBeNull();
  });
  test("RC15: an id with two numbers stays done until the highest is answered and an open read ends", () => {
    let state = page(newMailbox(), [copy(40, "x"), copy(41), copy(45, "x")], 45).state;
    state = complete(state, "x", true);
    state = acknowledge(state, spot(40), [], false, "m1");
    expect(state.done.get("x")?.highest).toBe(45n);
    state = complete(state, "m41", true);
    expect(place(state)).toEqual(spot(45));
    state = acknowledge(state, spot(45), [], true, "m1");
    expect(state.done.has("x")).toBe(true);
    state = takePage(
      state,
      { version: 0, store: "m1", after: 45n },
      {
        mailbox_id: "m1",
        through: spot(45),
        copies: [copy(45, "x")],
        gaps: [],
        more: false,
      },
      new Set()
    ).state;
    expect(state.copies).toEqual([]);
    expect(state.done.has("x")).toBe(false);
  });
  test("RD6: a previously hidden id is not treated as handled by its lower number", () => {
    let state = complete(page(newMailbox(), [copy(9)], 9).state, "m9", true);
    state = page(cut(state), [copy(7), copy(9)], 9).state;
    expect(place(state)).toBeUndefined();
    expect(state.done.has("m7")).toBe(false);
  });
  test("LO1: another store keeps handled identities but no old copy number", () => {
    const old = complete(page(newMailbox(), [copy(5)], 5).state, "m5", true);
    const reset = otherMailbox(old, "m2");
    expect(reset.copies).toEqual([]);
    expect(reset.reach).toBe(0n);
    expect(reset.done.get("m5")?.highest).toBe(0n);
    const next = page(reset, [copy(2, "m5"), copy(5, "different")], 5).state;
    expect(place(next)).toEqual(spot(2));
    expect(next.done.get("m5")?.highest).toBe(2n);
  });
  test("LO8: mixed-log copies keep their own log identities", () => {
    let state = page(newMailbox(), [copy(5), copy(6), copy(7, "m7", "l2")], 7).state;
    state = complete(complete(state, "m5", true), "m7", true);
    expect(place(state)).toEqual(spot(5));
    expect(handled(state, "l2")).toEqual(copy(7, "m7", "l2"));
  });
});

describe("gaps and the independent receipt check", () => {
  test("GP1, GP3, GP5, GP6: the whole gap name matters, and unknown kinds survive unchanged", () => {
    let state = saveGap(ready(), gap);
    const joined = { ...gap, since: 9, kind: "future_loss" };
    const next = takePage(
      state,
      { version: 0, store: "m1", after: 40n },
      {
        mailbox_id: "m1",
        through: spot(40),
        copies: [],
        gaps: [gap, joined],
        more: false,
      },
      new Set()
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
    const inRead = acknowledge(saveGap(ready(), gap), spot(40), [gap], true, "m1");
    expect(
      takePage(
        inRead,
        { version: 0, store: "m1", after: 40n },
        {
          mailbox_id: "m1",
          through: spot(40),
          copies: [],
          gaps: [gap],
          more: false,
        },
        new Set()
      ).gaps
    ).toEqual([]);
  });
  test("LO1: an old store's late receipt answer cannot retire a new store's copies or gaps", () => {
    const state = saveGap(otherMailbox(ready(), "m2"), gap);
    expect(acknowledge(state, spot(100), [gap], false, "m1")).toBe(state);
  });
  test("rule 4: all three checks reject an unsafe finished receipt", () => {
    const state = complete(page(newMailbox(), [copy(5), copy(6)], 6).state, "m5", true);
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
  const state = isNext(newMailbox(), live(), gate).state;
  expect(state.reach).toBe(41n);
  const next = takePage(
    state,
    { version: 0 },
    {
      mailbox_id: "m1",
      through: spot(41),
      copies: [copy(41)],
      gaps: [],
      more: false,
    },
    new Set()
  );
  expect(next.kind).toBe("page");
});

test("LO1: an identity not seen in the new store survives other answered pages", () => {
  let state = otherMailbox(complete(page(newMailbox(), [copy(5)], 5).state, "m5", true), "m2");
  state = page(state, [], 3).state;
  state = acknowledge(state, spot(3), [], false, "m2");
  expect(state.done.has("m5")).toBe(true);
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
    newMailbox(),
    [1, 2, 3, 4, 5].map((n) => copy(n)),
    5
  ).state;
  const old = { version: state.version, store: "m1", after: 5n };
  state = reread(complete(state, "m1", true));
  const late = takePage(
    state,
    old,
    {
      mailbox_id: "m1",
      through: spot(6),
      copies: [copy(6)],
      gaps: [],
      more: false,
    },
    new Set()
  );
  expect(late.kind).toBe("stale");
  expect(late.state).toBe(state);
  expect(place(late.state)).toEqual(spot(1));
  const reset = page(
    late.state,
    [2, 3, 4, 5, 6].map((n) => copy(n)),
    6
  );
  expect(reset.state.copies.map(({ message_id }) => message_id)).toEqual([
    "m2",
    "m3",
    "m4",
    "m5",
    "m6",
  ]);
});

test("RC6: an open retained copy beyond the reading cannot invent a place below itself", () => {
  let state = page(newMailbox(), [copy(5), copy(7)], 7).state;
  state = complete(state, "m5", true);
  state = page(cut(state), [], 6, new Set(["m7"])).state;
  expect(place(state)).toEqual(spot(6));
});

test("RD12: a wait without this mailbox's through cannot end its reset", () => {
  const state = reread(ready());
  const next = takePage(
    state,
    { version: state.version },
    {
      mailbox_id: "m1",
      through: undefined,
      copies: [],
      gaps: [],
      more: false,
      until: 3000,
    },
    new Set()
  );
  expect(next.state.reading).toBe("again");
  expect(readWanted(next.state, { now: 3000, isFree: false })?.after).toBeUndefined();
});

test("LV3, GP1: heartbeat demand reads without requiring a new live copy", () => {
  expect(readWanted({ ...ready(), reach: 42n }, { now: 0, isFree: true })?.reach).toBe(42n);
  expect(readWanted(ready(), { now: 0, isFree: true, gaps: true })?.after).toBe(40n);
});

test("LV9, NF5: an unknown kind and a too-large body take their next number for later interpretation", () => {
  expect(isNext(ready(), live({ kind: "future_kind" }), gate).kind).toBe("give");
  expect(isNext(ready(), live({ kind: "too_large" }), gate).kind).toBe("give");
});

test("rule 4: a known retained spot beyond the reading is not safe for a receipt", () => {
  let state = page(newMailbox(), [copy(5), copy(7)], 7).state;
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
      { version: state.version, store: "m1", after: 40n },
      {
        mailbox_id: "m1",
        through: spot(40),
        copies: [],
        gaps: [different],
        more: false,
      },
      new Set()
    );
    expect(next.gaps).toEqual([different]);
  }
});

test("rule 3: a reading reset retains the numbers of dropped copies as reach", () => {
  expect(reread(ready()).reach).toBe(40n);
});

test("RC2, RC15: page output omits held, done and just-confirmed ids and gives a duplicated id once", () => {
  let state = page(newMailbox(), [copy(1), copy(2)], 2).state;
  state = complete(state, "m1", true);
  const next = page(cut(state), [copy(1), copy(2), copy(3, "x"), copy(4, "x")], 4, new Set(["m2"]));
  expect(next.copies.map(({ message_id }) => message_id)).toEqual(["x"]);
  const confirmed = acknowledge(next.state, spot(4), [], true, "m1");
  expect(
    takePage(
      confirmed,
      { version: confirmed.version, store: "m1", after: 4n },
      {
        mailbox_id: "m1",
        through: spot(4),
        copies: [copy(4, "x")],
        gaps: [],
        more: false,
      },
      new Set()
    ).copies
  ).toEqual([]);
});

test("rule 4: an answered place says nothing until the handled prefix advances", () => {
  let state = page(newMailbox(), [copy(1), copy(2), copy(3)], 3).state;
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
  state = acknowledge(state, spot(1), [], false, "m1");
  expect(place(state)).toBeUndefined();
});

test("LO1: live copies from a store left in this run cannot switch the mailbox back", () => {
  let state = otherMailbox(complete(page(newMailbox(), [copy(5)], 5).state, "m5", true), "m2");
  state = page(state, [copy(2, "m5"), copy(3)], 3).state;
  const old = live({ seq: 6n, before: 5n });
  const late = isNext(state, old, gate);
  expect(late.kind).toBe("read");
  expect(late.state.store).toBe("m2");
  expect(late.state.reach).toBe(0n);
  const repeated = isNext(late.state, old, gate);
  expect(repeated.state).toBe(late.state);
  const read = readWanted(repeated.state, { now: 0, isFree: true });
  expect(read).toEqual({ version: repeated.state.version, otherStore: "m1" });
  const sameStore = takePage(
    repeated.state,
    read ?? { version: -1 },
    {
      mailbox_id: "m2",
      through: spot(3),
      copies: [],
      gaps: [],
      more: false,
    },
    new Set()
  );
  expect(readWanted(sameStore.state, { now: 0, isFree: true })).toBeUndefined();
  expect(late.state.number.seq).toBe(3n);
  expect(late.state.done.get("m5")?.highest).toBe(2n);
  const current = isNext(sameStore.state, live({ mailbox_id: "m2", ...copy(4), before: 3n }), gate);
  expect(current.kind).toBe("give");
  state = cut(current.state);
  const restored = takePage(
    state,
    { version: state.version },
    {
      mailbox_id: "m1",
      through: spot(6),
      copies: [copy(6)],
      gaps: [],
      more: false,
    },
    new Set()
  );
  expect(restored.kind).toBe("page");
  expect(restored.state.store).toBe("m1");
  expect(isNext(restored.state, live({ ...copy(7), before: 6n }), gate).kind).toBe("give");
  const previous = isNext(restored.state, live({ mailbox_id: "m2", ...copy(4), before: 3n }), gate);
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
  expect(readWanted(late, { now: 0, isFree: true })).toEqual({ version: 1, otherStore: "m1" });
  expect(otherMailbox(late, "m1")).toBe(late);
  expect(otherMailbox(state, "m2")).toBe(state);
});

test("rule 4: a page from the place that brings an unhandled copy below the answered place counts", () => {
  let state = acknowledge(page(newMailbox(), [], 9).state, spot(9), [], false, "m1");
  const next = page(cut(state), [copy(7)], 9);
  expect(next.copies).toEqual([mail(copy(7))]);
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
    { version: state.version, store: "m1", after: 40n },
    {
      mailbox_id: "m1",
      through: spot(40),
      copies: [],
      gaps: [{ ...wentTo, to: "s3" }],
      more: false,
    },
    new Set()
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
    const next = takeLive(ready(), { mailbox_id: "m1", copy }, { ...gate, isOwn: true });
    expect([next.kind, next.state.number.seq]).toEqual([kind, number]);
  }
});
