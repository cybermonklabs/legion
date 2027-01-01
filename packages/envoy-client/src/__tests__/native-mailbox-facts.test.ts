import { describe, expect, test } from "bun:test";
import type { SessionMailPage } from "@legion/contracts/envoy-native";
import { gapIdOf } from "../../test/native/hex-id";
import {
  askNow,
  askUnnamed,
  confirmed,
  copy,
  free,
  gap,
  ids,
  MailboxRun,
  mailPage,
  numbered,
  numberOf,
  page,
  ready,
  spot,
  started,
  take,
  wanted,
} from "../../test/native/mailbox-bench";
import {
  complete,
  cut,
  handled,
  hearReach,
  isSafe,
  type Mailbox,
  newMailbox,
  otherMailbox,
  pageWait,
  reread,
  saveGap,
  standingPlace,
} from "../native/mailbox";

describe("a try of a read", () => {
  const wait = { retry_after_ms: 60 * 60_000 };
  function twoTries() {
    const run = new MailboxRun();
    run.reads([copy(1, "a")], 1);
    run.beats(2);
    const older = run.asks();
    const newer = run.asks();
    run.isAnswered(newer, [copy(2, "b")], 2);
    return { run, older, newer };
  }

  test("a page of the other try gives nothing, although its read asked after the same number", () => {
    const { run, older } = twoTries();
    const late = run.isAnswered(older, [copy(2, "b"), copy(3, "c")], 3);
    expect(late).toMatchObject({ kind: "stale", copies: [] });
    expect(run.given).toEqual(["a", "b"]);
    expect(run.state.number.seq).toBe(2n);
  });

  test("a second answer to one request says nothing: no number, no wait and no higher end", () => {
    const { run, newer } = twoTries();
    run.isAnswered(newer, [copy(5, "b")], 5, wait);
    expect(numberOf(run.state, "b")).toBe(2n);
    expect(run.isReadDue({ gaps: true })).toBe(true);
    expect(run.isReadDue()).toBe(false);
  });

  test("the page of a try that was given up says nothing", () => {
    const { run, older } = twoTries();
    run.givesUp(older);
    run.isAnswered(older, [copy(5, "b")], 5, wait);
    expect(numberOf(run.state, "b")).toBe(2n);
    expect(run.isReadDue({ gaps: true })).toBe(true);
  });

  for (const [ms, number] of [
    [119_999, 5n],
    [120_000, 2n],
  ] as const)
    test(`its page is heard for less than two minutes: after ${ms} ms message b has the number ${number}`, () => {
      const { run, older } = twoTries();
      run.now = ms;
      run.isAnswered(older, [copy(5, "b")], 5);
      expect(numberOf(run.state, "b")).toBe(number);
    });

  for (const [ms, isKnown] of [
    [119_999, true],
    [120_000, false],
  ] as const)
    test(`a handled message stays known while a try is on its way: after ${ms} ms it is ${isKnown}`, () => {
      const { run } = twoTries();
      for (const id of ["a", "b"]) run.handles(id);
      const receipt = run.sends();
      run.now = ms;
      run.isConfirmed(receipt);
      expect(run.state.identities.has("b")).toBe(isKnown);
    });
});

describe("a dropped page", () => {
  function moved() {
    const run = new MailboxRun();
    run.reads([copy(1, "a")], 1);
    run.beats(2);
    const older = run.asks();
    run.reads([copy(2, "b")], 2);
    return { run, older };
  }

  test("raises the highest number that was heard of, and one read goes for it", () => {
    const { run, older } = moved();
    run.isAnswered(older, [copy(2, "b"), copy(4, "d")], 4);
    expect(run.isReadDue()).toBe(true);
    expect(run.asks()).toEqual(expect.objectContaining({ after: new Map([["s", 2n]]), reach: 4n }));
  });

  test("raises nothing for the present mailbox if it names one that was left", () => {
    const { run, older } = moved();
    run.names("m2");
    run.reads([], 0, { mailbox_id: "m2" });
    run.isAnswered(older, [copy(4, "d")], 4, { retry_after_ms: 60_000 });
    expect(run.isReadDue()).toBe(false);
    run.beats(1, "m2");
    expect(run.asks()).toMatchObject({ mailbox_id: "m2", reach: 1n });
  });

  test("asks for no further read by its word more", () => {
    const { run, older } = moved();
    run.isAnswered(older, [], 2, { more: true });
    expect(run.isReadDue()).toBe(false);
    expect(run.hears(copy(3, "c"))).toBe("give");
  });

  test("tells no gap and raises no place", () => {
    const { run, older } = moved();
    expect(run.isAnswered(older, [], 5, { gaps: [gap] }).gaps).toEqual([]);
    for (const id of ["a", "b"]) run.handles(id);
    expect(run.sends()?.place).toBe(2n);
  });
});

describe("a page that names another mailbox than the present one", () => {
  test("counts nothing for the mailbox that a live copy has named meanwhile", () => {
    const run = new MailboxRun();
    const first = run.asks();
    expect(run.hears(copy(3, "x"), "m2")).toBe("read");
    expect(run.isAnswered(first, [copy(5, "x")], 5)).toMatchObject({ kind: "stale", copies: [] });
    expect(run.state).toMatchObject({ store: "m2", reading: "none", reach: 3n });
    expect(numberOf(run.state, "x")).toBe(3n);
  });
});

describe("a page without a place for the own mailbox", () => {
  const waits = { through: new Map(), retry_after_ms: 1000 };

  test("begins no reading, so what was put off and dropped comes again and no receipt passes it", () => {
    const run = new MailboxRun();
    const five = [1, 2, 3, 4, 5].map((seq) => copy(seq));
    run.reads(five, 5);
    run.connects();
    run.reads(five, 5);
    run.handles("m1");
    for (const { message_id } of five.slice(1)) run.putsOff(message_id);
    run.isAnswered(run.asks(), [], 0, waits);
    expect(run.sends()?.place).toBe(1n);
    expect(run.isReadDue()).toBe(false);
    run.now = 1000;
    const next = run.asks();
    expect(next.after).toEqual(new Map());
    expect(ids(run.isAnswered(next, five, 5).copies)).toEqual(["m2", "m3", "m4", "m5"]);
  });

  test("leaves the read of a recovery owed, and brings its gaps", () => {
    const run = new MailboxRun();
    run.reads([copy(1, "a")], 1);
    run.recovers();
    run.isAnswered(run.asks(), [], 0, { ...waits, gaps: [gap] });
    expect(run.told).toEqual([gap]);
    run.now = 1000;
    expect(run.isReadDue({ isFree: false, hasWaiting: true })).toBe(true);
  });

  test("ends its read, so the page of the other try is late", () => {
    const run = new MailboxRun();
    run.reads([], 1);
    run.beats(2);
    const [first, second] = [run.asks(), run.asks()];
    run.isAnswered(first, [], 0, waits);
    expect(run.isAnswered(second, [copy(2, "b")], 2)).toMatchObject({ kind: "stale", copies: [] });
  });
});

describe("the check for another mailbox is a read from the start", () => {
  function checking() {
    const run = new MailboxRun();
    run.reads([], 0, { mailbox_id: "m0" });
    run.names("m1");
    run.reads([copy(1, "a"), copy(2, "b")], 2);
    return run;
  }

  test("a receipt that is answered while it is owed lets no message be forgotten", () => {
    const run = checking();
    run.handles("a");
    const receipt = run.sends();
    expect(run.hears(copy(9, "z"), "m0")).toBe("read");
    run.isConfirmed(receipt);
    run.isAnswered(run.asks(), [copy(1, "a"), copy(2, "b")], 2);
    expect(run.sends()?.place).toBe(1n);
    expect(run.given).toEqual(["a", "b"]);
  });

  test("a page of it that ends below the number leaves the higher number as heard of", () => {
    const run = checking();
    expect(run.hears(copy(3, "c"))).toBe("give");
    run.names("m0");
    run.isAnswered(run.asks(), [copy(1, "a"), copy(2, "b")], 2);
    expect(run.isReadDue()).toBe(true);
    expect(run.asks()).toEqual(expect.objectContaining({ after: new Map([["s", 2n]]), reach: 3n }));
  });
});

describe("a receipt counts for the mailbox that it names", () => {
  function crossed() {
    const run = new MailboxRun();
    run.reads([copy(1, "a"), copy(2, "b")], 2);
    run.handles("a");
    return { run, receipt: run.sends() };
  }

  test("a lower place that a page has shown there still counts after a way over another mailbox", () => {
    const { run, receipt } = crossed();
    run.connects();
    run.reads([copy(1, "a"), copy(2, "b")], 2);
    run.names("m2");
    run.reads([copy(2, "b")], 2);
    run.isConfirmed(receipt);
    expect(run.state.answered).toBeUndefined();
  });

  test("a lower place that a page has shown in another mailbox does not count", () => {
    const { run, receipt } = crossed();
    run.names("m2");
    run.reads([copy(1, "x")], 1, { mailbox_id: "m2" });
    run.names("m1");
    run.reads([copy(2, "b")], 2);
    run.isConfirmed(receipt);
    expect(run.state.answered).toEqual(spot(1));
    expect(run.sends()).toBeUndefined();
  });

  test("an answer that no longer counts for the place still confirms the gaps that it names", () => {
    const run = new MailboxRun();
    run.reads([copy(1, "a"), copy(2, "b")], 2, { gaps: [gap] });
    run.saves(gap);
    run.handles("a");
    const receipt = run.sends();
    run.connects();
    run.reads([copy(1, "a"), copy(2, "b")], 2);
    run.isConfirmed(receipt);
    expect(run.sends()).toMatchObject({ place: 1n, gaps: [] });
  });

  test("a second receipt that went out after the page counts", () => {
    const { run, receipt } = crossed();
    run.connects();
    run.reads([copy(1, "a"), copy(2, "b")], 2);
    run.isConfirmed(receipt);
    run.isConfirmed(run.sends());
    expect(run.sends()).toBeUndefined();
  });

  test("a place of another program above the one that a page has shown does not count", () => {
    const { run, receipt } = crossed();
    run.connects();
    run.reads([copy(2, "b")], 2);
    run.isConfirmed(receipt, spot(2));
    expect(run.sends()?.place).toBe(1n);
  });
});

test("RC15: a live copy of a handled message takes the number that is next, and is not given", () => {
  const run = new MailboxRun();
  run.reads([copy(1, "x"), copy(2, "y")], 2);
  run.handles("x");
  expect(run.hears(copy(3, "x"))).toBe("known");
  expect(run.hears(copy(4, "z"))).toBe("give");
  expect(run.given).toEqual(["x", "y", "z"]);
});

describe("rule 5: only a page from the start of the same mailbox shows a lower place", () => {
  const both = [copy(1, "a"), copy(2, "b")];
  const waits = { through: new Map(), retry_after_ms: 1000 };

  function isOut() {
    const run = new MailboxRun();
    run.reads(both, 2);
    run.handles("a");
    const receipt = run.sends();
    run.putsOff("b");
    return { run, receipt };
  }

  function twoFirstReads() {
    const run = new MailboxRun();
    const [first, second] = [run.asks(), run.asks()];
    run.isAnswered(first, [copy(1, "a")], 1);
    return { run, second };
  }

  test("one that begins right behind the place of the receipt leaves its answer", () => {
    const { run, receipt } = isOut();
    run.reads([copy(2, "b")], 2);
    run.isConfirmed(receipt);
    expect(run.sends()).toBeUndefined();
  });

  test("one that showed a lower one counts, also where a page after a number comes behind it", () => {
    const { run, receipt } = isOut();
    run.reads(both, 2);
    run.beats(3);
    run.reads([copy(3, "c")], 3);
    run.isConfirmed(receipt);
    expect(run.sends()?.place).toBe(1n);
  });

  test("a page after a number shows none, though it brings the copy that the receipt names", () => {
    const run = new MailboxRun();
    run.reads([], 1);
    run.isConfirmed(run.sends());
    run.beats(2);
    const read = run.asks();
    expect(run.hears(copy(2, "b"))).toBe("give");
    run.handles("b");
    const receipt = run.sends();
    expect(receipt?.place).toBe(2n);
    run.isAnswered(read, [copy(2, "b")], 2);
    run.isConfirmed(receipt);
    expect(run.sends()).toBeUndefined();
  });

  test("a dropped page of a mailbox that was left takes nothing back in the present one", () => {
    const { run, second } = twoFirstReads();
    run.names("m2");
    run.reads([copy(1, "b")], 1, { mailbox_id: "m2" });
    run.handles("b");
    run.isConfirmed(run.sends());
    expect(run.isAnswered(second, [copy(1, "a")], 1).kind).toBe("stale");
    expect(run.sends()).toBeUndefined();
  });

  test("a dropped page that names no place takes nothing back", () => {
    const { run, second } = twoFirstReads();
    run.handles("a");
    run.isConfirmed(run.sends());
    expect(run.isAnswered(second, [], 0, waits).kind).toBe("stale");
    expect(run.sends()).toBeUndefined();
  });
});

test("a message that came live and that the first page does not show keeps its number there", () => {
  const run = new MailboxRun();
  const first = run.asks();
  run.hears(copy(3, "x"));
  run.isAnswered(first, [], 3);
  run.connects();
  run.reads([copy(2, "x")], 2, { more: true });
  run.handles("x");
  run.isConfirmed(run.sends());
  run.reads([copy(3, "x")], 3);
  expect(run.given).toEqual(["x"]);
});

test("a heartbeat with a higher number leads to one read, and one with an older number to none", () => {
  const run = new MailboxRun();
  run.reads([], 4);
  run.beats(6);
  run.beats(5);
  expect(run.asks().reach).toBe(6n);
  run.reads([], 6);
  run.beats(5);
  expect(run.isReadDue()).toBe(false);
});

describe("a read names the highest number that was heard of, until the reading reaches it", () => {
  function atFive(): MailboxRun {
    const run = new MailboxRun();
    run.reads([copy(5)], 5);
    return run;
  }

  for (const [what, happens, number] of [
    ["a heartbeat with an older number", (run) => run.beats(4), 5n],
    ["a heartbeat with the own number", (run) => run.beats(5), 5n],
    ["a live copy that is next", (run) => run.hears(copy(6)), 6n],
    [
      "a page that brings the number",
      (run) => {
        run.beats(6);
        run.reads([copy(6)], 6);
      },
      6n,
    ],
  ] satisfies readonly [string, (run: MailboxRun) => unknown, bigint][])
    test(`${what} leaves none for the next read`, () => {
      const run = atFive();
      happens(run);
      const read = run.asks({ gaps: true });
      expect(read.after).toEqual(new Map([["s", number]]));
      expect(read.reach).toBeUndefined();
    });

  test("a live copy that is next leaves the higher one of a heartbeat, and one read goes for it", () => {
    const run = atFive();
    run.beats(7);
    expect(run.hears(copy(6))).toBe("give");
    expect(run.isReadDue()).toBe(true);
    expect(run.asks()).toEqual(expect.objectContaining({ after: new Map([["s", 6n]]), reach: 7n }));
  });

  test("the first read of a connection names one that the connection before had reached", () => {
    const run = new MailboxRun();
    run.reads([], 5);
    run.connects();
    run.beats(5);
    expect(run.asks()).toEqual(
      expect.objectContaining({ mailbox_id: "m1", after: new Map(), reach: 5n })
    );
  });
});

test("a copy whose number a page names under the restored log is confirmed under that log", () => {
  let state = numbered(started(copy(1, "a")), [], 1, {
    through: new Map([["s", spot(1, 4, "l2")]]),
  }).state;
  expect(standingPlace(state)).toBeUndefined();
  state = complete(state, "a", true);
  expect(standingPlace(state)).toEqual(spot(1, 4, "l2"));
  expect(isSafe(state, [], new Map(), spot(1, 4, "l2"))).toBe(true);
});

test("RC8: a handled message that a page shows again under the restored log stays the newest one of the log before", () => {
  const before = cut(complete(started(copy(1, "a")), "a", true));
  const { state } = numbered(before, [copy(1, "a", "l2")], 1, {
    through: new Map([["s", spot(1, 10, "l2")]]),
  });
  expect(["l1", "l2"].map((log) => handled(state, log)?.log_id)).toEqual(["l1", "l2"]);
});

describe("the newest message that the host handled outlives its mailbox", () => {
  const inTwo = (log_id: string, seq: number) => {
    const first = complete(page(newMailbox("s"), [copy(5, "a", "l2")], 5).state, "a", true);
    const moved = page(otherMailbox(first, "m2"), [copy(seq, "b", log_id)], seq).state;
    return complete(moved, "b", true);
  };
  const names = (state: Mailbox, log: string) => [
    handled(state, log)?.message_id,
    handled(confirmed(state, spot(9), [], "m2"), log)?.message_id,
  ];

  test("within one log the later place in the log counts, whichever mailbox it is of", () => {
    expect(names(inTwo("l2", 3), "l2")).toEqual(["a", "a"]);
    expect(names(inTwo("l2", 9), "l2")).toEqual(["b", "b"]);
  });
  test("between two logs the message of the present log counts", () => {
    expect(names(inTwo("l1", 9), "l2")).toEqual(["a", "a"]);
    expect(names(inTwo("l1", 9), "l1")).toEqual(["b", "b"]);
  });
  test("a copy that the host still had open at the move counts once it is handled", () => {
    const first = page(newMailbox("s"), [copy(5, "a")], 5).state;
    const moved = page(otherMailbox(first, "m2"), [], 0).state;
    expect(handled(moved, "l1")).toBeNull();
    expect(handled(complete(moved, "a", true), "l1")?.message_id).toBe("a");
  });
});

test("a confirmed gap stays known: a page that names it much later tells nothing, and a receipt names it again", () => {
  let state = confirmed(saveGap(ready(), gap), spot(40), [gap]);
  state = confirmed(numbered(state, [copy(41)], 41).state, spot(40));
  const next = numbered(state, [], 41, { gaps: [gap] });
  expect(next.gaps).toEqual([]);
  expect(next.state.savedGaps).toEqual([gapIdOf(gap)]);
});

test("rule 8: a refused message stays known, also once both places have passed it", () => {
  const state = confirmed(complete(started(copy(1, "a")), "a", false), spot(1));
  expect(state.passed).toEqual([spot(1)]);
  const next = page(cut(state), [copy(1, "a"), copy(2, "b")], 2);
  expect(ids(next.copies)).toEqual(["b"]);
  expect(standingPlace(next.state)).toEqual(spot(1));
});

describe("the end of a recovery: a page is past the gaps of the own mailbox", () => {
  const wait = { retry_after_ms: 1000 };
  test("with a copy of the own session, although it names a wait", () => {
    expect(numbered(ready(), [copy(41)], 41, wait).isPastGaps).toBe(true);
    const first = take(askNow(newMailbox("s")), mailPage([copy(1)], spot(1), wait));
    expect(first.isPastGaps).toBe(true);
  });
  test("with a place that only goes further than the read's number, although it names a wait", () => {
    expect(numbered(ready(), [], 41, wait).isPastGaps).toBe(true);
  });
  test("as the last page, without a wait", () => {
    expect(numbered(ready(), [], 40).isPastGaps).toBe(true);
    expect(page(newMailbox("s"), [], 0).isPastGaps).toBe(true);
  });
  test("but not where it ends below the number that its read named", () => {
    const state = hearReach(cut(ready()), "m1", 50n);
    const short = page(state, [], 45);
    expect(short.state.hasMore).toBe(false);
    expect(wanted(short.state, free)).toMatchObject({ after: new Map([["s", 45n]]), reach: 50n });
    expect(short.isPastGaps).toBe(false);
    expect(page(state, [], 50).isPastGaps).toBe(true);
  });
  test("but not where the record has no room for a gap: that page is read, though it ends below the number that its read named", () => {
    const asked = askNow(hearReach(ready(), "m1", 50n));
    const full = { gaps: [gap], gaps_full: true } as const;
    expect(take(asked, mailPage([], spot(40), full))).toMatchObject({
      kind: "page",
      gaps: [gap],
      state: { hasMore: true },
      isPastGaps: false,
    });
    expect(take(asked, mailPage([], spot(40), { gaps: [gap] })).kind).toBe("unreadable");
  });
  test("but not with none of these", () => {
    expect(numbered(ready(), [], 40, wait).isPastGaps).toBe(false);
    const first = take(askNow(newMailbox("s")), mailPage([], spot(40), wait));
    expect(first.isPastGaps).toBe(false);
    const other = { ...copy(41), session: "s0" };
    expect(numbered(ready(), [other], 40, wait).isPastGaps).toBe(false);
    const cut = take(askNow(newMailbox("s")), mailPage([], spot(40), { gaps: [gap], more: true }));
    expect(cut.isPastGaps).toBe(false);
  });
});

describe("a wait that a page names", () => {
  const LONG = 60_000;
  const pageOf = (mailbox_id: string, changes: Partial<SessionMailPage> = {}) =>
    mailPage([], spot(40), { mailbox_id, ...changes });
  const waits = { retry_after_ms: LONG };

  function twoLate() {
    const older = askUnnamed(ready());
    const newer = askUnnamed(older.state);
    return { state: reread(newer.state), older: older.call, newer: newer.call };
  }

  test("a dropped page's wait stays once a live copy makes its mailbox the present one", () => {
    const { state, newer } = twoLate();
    const late = take({ state, call: newer }, pageOf("m2", waits));
    expect(late.kind).toBe("stale");
    expect(pageWait(otherMailbox(late.state, "m2"))).toBe(LONG);
  });

  test("the page of an older read ends no wait of another mailbox", () => {
    const { state, older, newer } = twoLate();
    const late = take({ state, call: newer }, pageOf("m2", waits)).state;
    expect(pageWait(take({ state: late, call: older }, pageOf("m1")).state)).toBe(LONG);
  });

  test("the page of a newer read ends the wait of another mailbox, also where it is dropped", () => {
    const { state, older, newer } = twoLate();
    const late = take({ state, call: older }, pageOf("m2", waits)).state;
    expect(pageWait(late)).toBe(LONG);
    expect(pageWait(take({ state: late, call: newer }, pageOf("m1")).state)).toBeUndefined();
  });
});
