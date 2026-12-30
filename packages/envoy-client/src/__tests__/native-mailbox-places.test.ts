import { describe, expect, test } from "bun:test";
import type { SessionMailPage, SessionMessageCopy } from "@legion/contracts/envoy-native";
import {
  acknowledge,
  complete,
  cut,
  isNext,
  isPlaceNew,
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
  sendPlace,
  standingPlace,
  takePage,
} from "../native/mailbox";

const spot = (seq: number): Spot => ({
  seq: BigInt(seq),
  log_seq: BigInt(seq * 10),
  log_id: "l1",
});
const copy = (seq: number, message_id: string): SessionMessageCopy => ({
  ...spot(seq),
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
const GATE = {
  isOwn: true,
  firstList: { log_id: "l1", list_seq: 9n },
  isFree: true,
  isKnown: false,
  hasWaiting: false,
};
const FREE = { now: 0, isFree: true };

function read(state: Mailbox): ReadCall {
  const call = readWanted(state, FREE);
  if (call === undefined) throw new Error("no read is wanted");
  return call;
}

function answer(
  state: Mailbox,
  call: ReadCall,
  copies: readonly SessionMessageCopy[],
  through: number,
  { store = "m1", keep = [] }: { readonly store?: string; readonly keep?: readonly string[] } = {}
) {
  const page: SessionMailPage = {
    mailbox_id: store,
    log_id: "l1",
    through: new Map([["s", spot(through)]]),
    copies,
    gaps: [],
    given_again: [],
    more: false,
  };
  return takePage(state, call, page, new Set(keep), 0, () => 0);
}

const started = (...copies: readonly SessionMessageCopy[]): Mailbox => {
  const state = newMailbox("s");
  return answer(state, read(state), copies, Number(copies.at(-1)?.seq ?? 0n)).state;
};

const answered = (state: Mailbox, seq: number): Mailbox =>
  acknowledge(state, spot(seq), [], false, "m1");

const firstHandledSecondOpen = (): Mailbox =>
  acknowledge(complete(started(copy(1, "a"), copy(2, "b")), "a", true), spot(1), [], false, "m1");

test("rule 4: a service whose place went back is told the library's own place again", () => {
  const state = acknowledge(firstHandledSecondOpen(), spot(0), [], false, "m1");
  expect(place(state)).toEqual(spot(1));
  expect(isSafe(state, [], new Map(), spot(1))).toBe(true);
  expect(place(complete(state, "b", true))).toEqual(spot(2));
});

test("rule 4: another program's higher place ends no copy that the host still has", () => {
  let state = acknowledge(firstHandledSecondOpen(), spot(2), [], false, "m1");
  expect(place(state)).toBeUndefined();
  expect(isSafe(state, [], new Map(), spot(2))).toBe(false);
  state = complete(state, "b", true);
  expect(state.identities.get("b")?.highest).toBe(2n);
  expect(isSafe(state, [], new Map(), spot(2))).toBe(true);
  expect(acknowledge(state, spot(2), [], false, "m1").identities.has("b")).toBe(false);
});

test("rule 1: a copy that comes to light below the library's own place holds it back", () => {
  let state = acknowledge(complete(started(copy(2, "b")), "b", true), spot(2), [], false, "m1");
  state = acknowledge(state, spot(0), [], false, "m1");
  state = cut(state);
  const next = answer(state, read(state), [copy(1, "hidden")], 2);
  expect(next.copies.map(({ message_id }) => message_id)).toEqual(["hidden"]);
  expect(place(next.state)).toBeUndefined();
});

test("rule 3: a new reading reaches the highest copy that it dropped, past a page that ends earlier", () => {
  let state = cut(started(copy(1, "a"), copy(2, "b")));
  expect(read(state).reach).toBe(2n);
  state = answer(state, read(state), [copy(1, "a")], 1, { keep: ["a", "b"] }).state;
  state = reread(state);
  expect(read(state).reach).toBe(2n);
  state = answer(state, read(state), [copy(1, "a")], 1, { keep: ["a"] }).state;
  expect(read(state).reach).toBe(2n);
});

test("rule 1: a live copy that is not taken still raises the number of a handled message", () => {
  let state = complete(started(copy(1, "x"), copy(2, "y")), "x", true);
  const live = isNext(
    state,
    { mailbox_id: "m1", copy: copy(3, "x") },
    { ...GATE, isKnown: true, hasWaiting: true }
  );
  expect(live.kind).toBe("read");
  expect(live.state.number.seq).toBe(2n);
  state = acknowledge(live.state, spot(1), [], false, "m1");
  const next = answer(state, read(state), [copy(3, "x")], 3, { keep: ["y"] });
  expect(next.copies).toEqual([]);
});

test("rule 1: a live copy that is not taken raises the number of a message that the host still has", () => {
  let state = started(copy(1, "x"), copy(2, "y"));
  state = isNext(
    state,
    { mailbox_id: "m1", copy: copy(3, "x") },
    { ...GATE, isKnown: true, hasWaiting: true }
  ).state;
  state = acknowledge(complete(state, "x", true), spot(1), [], false, "m1");
  const next = answer(state, read(state), [copy(3, "x")], 3, { keep: ["y"] });
  expect(next.copies).toEqual([]);
});

test("rule 1: another program's higher place hides no unread copy that a later page brings", () => {
  let state = started(copy(1, "a"));
  state = acknowledge(complete(state, "a", true), spot(3), [], false, "m1");
  state = isNext(
    state,
    { mailbox_id: "m1", copy: copy(4, "d") },
    { ...GATE, hasWaiting: true }
  ).state;
  const next = answer(state, read(state), [copy(2, "b"), copy(3, "c"), copy(4, "d")], 4);
  expect(next.copies.map(({ message_id }) => message_id)).toEqual(["b", "c", "d"]);
});

test("rule 5: an unread copy in a numbered page below the answered place leaves that place answered", () => {
  let state = complete(started(copy(1, "x")), "x", true);
  state = acknowledge(state, spot(2), [], false, "m1");
  state = answer(state, read({ ...state, reach: 2n }), [copy(2, "y")], 2).state;
  expect(place(state)).toBeUndefined();
  state = complete(state, "y", true);
  expect(place(state)).toBeUndefined();
});

test("rule 4: what is handled behind an open copy still counts once that one is finished", () => {
  let state = started(copy(1, "a"), copy(2, "b"), copy(3, "c"));
  state = acknowledge(complete(state, "b", true), spot(2), [], false, "m1");
  state = acknowledge(complete(state, "a", true), spot(0), [], false, "m1");
  expect(place(state)).toEqual(spot(2));
});

test("rule 4: a live copy that is open leaves the end of the page before it as the place", () => {
  let state = acknowledge(started(), spot(0), [], false, "m1");
  state = answer(state, { ...read({ ...state, reach: 9n }), reach: 5n }, [copy(3, "c")], 5).state;
  state = isNext(state, { mailbox_id: "m1", copy: copy(6, "f") }, GATE).state;
  expect(place(state)).toBeUndefined();
  state = complete(state, "c", true);
  expect(place(state)).toEqual(spot(5));
  expect(isSafe(state, [], new Map(), spot(5))).toBe(true);
  expect(place(complete(state, "f", true))).toEqual(spot(6));
});

test("rule 1: a second number that a page showed outlives a new reading that ends before it", () => {
  let state = started(copy(1, "x"));
  state = isNext(
    state,
    { mailbox_id: "m1", copy: copy(3, "x") },
    { ...GATE, hasWaiting: true }
  ).state;
  state = answer(state, read(state), [copy(3, "x")], 3, { keep: ["x"] }).state;
  state = cut(state);
  const first = answer(state, read(state), [copy(1, "x")], 1);
  expect(first.copies).toHaveLength(1);
  state = acknowledge(complete(first.state, "x", true), spot(1), [], false, "m1");
  expect(answer(state, read(state), [copy(3, "x")], 3).copies).toEqual([]);
});

test("LV7: a first page of another mailbox than the one heard since asks once more, without a number", () => {
  const empty = newMailbox("s");
  const first = read(empty);
  let state = isNext(empty, { mailbox_id: "m2", copy: copy(3, "x") }, GATE).state;
  const late = answer(state, first, [], 0, { store: "m1" });
  expect(late.kind).toBe("stale");
  state = late.state;
  expect(state).toMatchObject({ store: "m2", reach: 3n });
  const again = read(state);
  expect(again.after.size).toBe(0);
  expect(again.mailbox_id).toBeUndefined();
  for (const [store, reach] of [
    ["m1", 0n],
    ["m2", 3n],
  ] as const) {
    const next = answer(state, again, [], 1, { store });
    expect(next.kind).toBe("page");
    expect(next.state).toMatchObject({ store, reach });
    expect(next.state.otherStore).toBeUndefined();
  }
});

test("LV7: the page of the first read's second try that names another mailbox than the first page asks once more", () => {
  const empty = newMailbox("s");
  const first = read(empty);
  const one = answer(empty, first, [copy(1, "x")], 1, { store: "m1" }).state;
  const two = answer(one, first, [], 0, { store: "m2" });
  expect(two).toMatchObject({ kind: "stale", copies: [] });
  expect(readWanted(two.state, FREE)).toBeDefined();
  const again = read(two.state);
  expect(again.after.size).toBe(0);
  expect(again.mailbox_id).toBeUndefined();
  for (const store of ["m1", "m2"]) {
    const next = answer(two.state, again, [], 1, { store }).state;
    expect(next.store).toBe(store);
    expect(next.otherStore).toBeUndefined();
  }
});

test("LV7: two tries of a read that named no mailbox bring pages of two, though the mailbox was known before", () => {
  const known = otherMailbox(newMailbox("s"), "m1");
  const unnamed = read(known);
  expect(unnamed.mailbox_id).toBeUndefined();
  const one = answer(known, unnamed, [], 0, { store: "m1" }).state;
  expect(answer(one, unnamed, [], 0, { store: "m1" })).toMatchObject({ kind: "stale", state: one });
  const two = answer(one, unnamed, [copy(1, "x")], 1, { store: "m2" });
  expect(two).toMatchObject({ kind: "stale", copies: [] });
  const again = readWanted(two.state, FREE);
  expect(again).toMatchObject({ after: new Map(), otherStore: "m2" });
  expect(answer(two.state, read(two.state), [copy(1, "x")], 1, { store: "m2" }).state.store).toBe(
    "m2"
  );
});

test("LV7: a mailbox that one page named is still asked for after another page has moved to a third", () => {
  const empty = newMailbox("s");
  const first = read(empty);
  const heard = otherMailbox(empty, "m1");
  const second = read(heard);
  const named = answer(heard, first, [], 0, { store: "m2" }).state;
  const moved = answer(named, second, [copy(1, "x")], 1, { store: "m3" }).state;
  expect(moved.store).toBe("m3");
  expect(readWanted(moved, FREE)).toMatchObject({ after: new Map(), otherStore: "m2" });
  for (const store of ["m2", "m3"]) {
    const settled = answer(moved, read(moved), [], 1, { store }).state;
    expect([settled.store, settled.otherStore]).toEqual([store, undefined]);
  }
  expect(otherMailbox(named, "m2").otherStore).toBeUndefined();
});

test("LV7: the second try of a read that named no mailbox asks once more for a third one, and not for one that was left", () => {
  const known = otherMailbox(newMailbox("s"), "m1");
  const unnamed = read(known);
  const moved = answer(known, unnamed, [], 0, { store: "m2" }).state;
  expect(moved.store).toBe("m2");
  const third = answer(moved, unnamed, [copy(1, "x")], 1, { store: "m3" });
  expect(third).toMatchObject({ kind: "stale", copies: [] });
  const again = readWanted(third.state, FREE);
  expect(again).toMatchObject({ after: new Map(), otherStore: "m3" });
  expect(answer(third.state, read(third.state), [], 0, { store: "m3" }).state.store).toBe("m3");
  const left = answer(moved, unnamed, [copy(1, "x")], 1, { store: "m1" });
  expect(readWanted(left.state, FREE)).toBeUndefined();
});

test("rule 4: a handled message that the first page shows again is confirmed again before it is forgotten", () => {
  let state = started(copy(1, "x"), copy(2, "y"));
  state = complete(complete(state, "x", true), "y", true);
  state = cut(acknowledge(state, spot(2), [], true, "m1"));
  state = answer(state, read(state), [copy(2, "y"), copy(3, "z")], 3).state;
  expect(place(state)).toEqual(spot(2));
  expect(state.identities.get("y")?.completed).toBe("host");
  expect(place(complete(state, "z", true))).toEqual(spot(3));
});

test("rule 13: a numbered page at the own place gives that number the name of the restored log", () => {
  const first = answer(newMailbox("s"), read(newMailbox("s")), [copy(1, "x")], 1).state;
  const state = complete(first, "x", true);
  const numbered = readWanted(state, { ...FREE, gaps: true });
  if (numbered === undefined) throw new Error("no read is wanted");
  const through = { seq: 1n, log_seq: 4n, log_id: "l2" };
  const page = {
    mailbox_id: "m1",
    log_id: "l2",
    copies: [],
    gaps: [],
    given_again: [],
    more: false,
  };
  const next = takePage(
    state,
    numbered,
    { ...page, through: new Map([["s", through]]) },
    new Set(),
    0,
    () => 0
  ).state;
  expect(next.ownPlace).toEqual(through);
  expect(isSafe(next, [], new Map(), next.ownPlace)).toBe(true);
});

describe("rule 5: a place that no receipt has named yet is told apart from one that goes again", () => {
  const handledTo = (state: Mailbox, last: number): Mailbox =>
    Array.from({ length: last }, (_, at) => `m${at + 1}`).reduce(
      (next, id) => complete(next, id, true),
      state
    );
  const four = (): Mailbox => started(...[1, 2, 3, 4].map((seq) => copy(seq, `m${seq}`)));
  test("HB12: answered as sent, what the host handled since is new", () => {
    const state = sendPlace(handledTo(four(), 1), spot(1));
    expect(place(state)).toEqual(spot(1));
    expect(isPlaceNew(state)).toBe(false);
    const next = answered(handledTo(state, 4), 1);
    expect(place(next)).toEqual(spot(4));
    expect(isPlaceNew(next)).toBe(true);
  });

  test("HB12: answered lower, the sent place is owed and not new, and a handled copy behind it is", () => {
    let state = answered(sendPlace(handledTo(four(), 2), spot(2)), 1);
    expect(place(state)).toEqual(spot(2));
    expect(isPlaceNew(state)).toBe(false);
    state = handledTo(state, 3);
    expect(isPlaceNew(state)).toBe(true);
    state = answered(sendPlace(state, spot(3)), 1);
    expect(place(state)).toEqual(spot(3));
    expect(isPlaceNew(state)).toBe(false);
  });

  test("HB12: an answered place above the own one leaves nothing to send, and an open copy no place", () => {
    const state = handledTo(four(), 3);
    expect(isPlaceNew(answered(state, 4))).toBe(false);
    expect(isPlaceNew(four())).toBe(false);
  });

  test("a receipt that names no place, or a lower one, takes nothing back", () => {
    const sent = sendPlace(handledTo(four(), 2), spot(2));
    for (const lower of [undefined, spot(1)])
      expect(isPlaceNew(answered(sendPlace(sent, lower), 0))).toBe(false);
  });

  test("it outlives the connection and a new reading, and ends with the mailbox", () => {
    const sent = sendPlace(handledTo(four(), 2), spot(2));
    let state = cut(sent);
    state = answer(state, read(state), [copy(3, "m3")], 3).state;
    state = answered(state, 1);
    expect(place(state)).toEqual(spot(2));
    expect(isPlaceNew(state)).toBe(false);
    let other = otherMailbox(sent, "m2");
    other = answer(other, read(other), [copy(1, "n1")], 1, { store: "m2" }).state;
    expect(isPlaceNew(complete(other, "n1", true))).toBe(true);
  });
});

describe("rule 3: after a recovery one read goes, although nothing is unread", () => {
  const idle = (): Mailbox => started(copy(1, "a"));

  test("FO5: it asks from the library's own number, until its page has come", () => {
    expect(readWanted(idle(), FREE)).toBeUndefined();
    let state = outdateReads(idle());
    const after = new Map([["s", 1n]]);
    expect(readWanted(state, FREE)).toEqual({ version: 1, mailbox_id: "m1", after });
    const again = read(state);
    state = answer(state, again, [], 1).state;
    expect(readWanted(state, FREE)).toBeUndefined();
  });

  test("a page that was asked for before the recovery does not settle it", () => {
    const early = read({ ...idle(), reach: 2n });
    const state = outdateReads(idle());
    const late = answer(state, early, [copy(2, "b")], 2);
    expect(late.kind).toBe("stale");
    expect(read(late.state).after).toEqual(new Map([["s", 1n]]));
  });

  test("it waits for a row that is full, and for the service's own wait", () => {
    const state = outdateReads(idle());
    expect(readWanted(state, { now: 0, isFree: false })).toBeUndefined();
    expect(readWanted(state, { ...FREE, hasWaiting: true })).toBeUndefined();
    const held = { ...state, rest: { until: 10 } };
    expect(readWanted(held, FREE)).toBeUndefined();
    expect(readWanted(held, { ...FREE, now: 10 })).toBeDefined();
  });

  test("the first page of a new connection settles it too", () => {
    let state = cut(outdateReads(idle()));
    state = answer(state, read(state), [], 1, { keep: ["a"] }).state;
    expect(readWanted(state, FREE)).toBeUndefined();
  });
});

for (const isDone of [false, true])
  test(`the own place stays below a copy that the host has open, also after a way over another mailbox${isDone ? ", and passes it once the host is done" : ""}`, () => {
    const open = complete(started(copy(1, "x"), copy(2, "y")), "y", true);
    const moved = otherMailbox(open, "m2");
    expect(moved.leftStores.get("m1")?.map(({ message_id }) => message_id)).toEqual(["x"]);
    const asked = read(moved);
    const away = isDone ? complete(moved, "x", true) : moved;
    const back = answer(away, asked, [], 1, { store: "m1", keep: ["x"] }).state;
    expect(back.store).toBe("m1");
    expect(place(back)?.seq).toBe(isDone ? 1n : undefined);
    expect(place(complete(back, "x", true))?.seq).toBe(1n);
  });

for (const isAlone of [true, false])
  test(`rule 4: a copy that comes to light at the own place leaves the end of what was finished before it, with nothing finished since the answer: ${isAlone}`, () => {
    let state = complete(started(copy(1, "a"), ...(isAlone ? [] : [copy(2, "b")])), "a", true);
    state = answered(isAlone ? state : complete(state, "b", true), 1);
    const asked = read({ ...state, reach: 3n });
    state = answer(state, asked, [], 3).state;
    expect(standingPlace(state)).toEqual(spot(3));
    state = answer(state, asked, [copy(3, "c")], 3).state;
    expect(standingPlace(state)).toEqual(spot(isAlone ? 1 : 2));
    expect(standingPlace(complete(state, "c", true))).toEqual(spot(3));
  });

test("rule 4: another program's place does not stand in for the own one when a copy comes to light there", () => {
  let state = answered(complete(started(copy(1, "a")), "a", true), 1);
  const asked = read({ ...state, reach: 3n });
  state = acknowledge(answer(state, asked, [], 3).state, spot(4), [], true, "m1");
  state = answer(state, asked, [copy(3, "c")], 3).state;
  expect(standingPlace(state)).toEqual(spot(1));
});

describe("rule 1: a message that the host has from a mailbox that was left", () => {
  const done = (state: Mailbox, store: string, place: number): Mailbox =>
    acknowledge(sendPlace(state, spot(place)), spot(place), [], false, store);

  for (const stores of [["m2"], ["m2", "m3"]])
    test(`keeps each number that is named for it on the way back, after ${stores.length} other mailboxes`, () => {
      let state = started(copy(1, "x"));
      for (const store of stores) {
        state = otherMailbox(state, store);
        state = answer(state, read(state), [], 1, { store, keep: ["x"] }).state;
      }
      state = answer(cut(state), read(cut(state)), [], 1, { keep: ["x"] }).state;
      expect(state.store).toBe("m1");
      const early = read({ ...state, reach: 5n });
      const late = answer(outdateReads(state), early, [copy(5, "x")], 5, { keep: ["x"] });
      expect(late.kind).toBe("stale");
      state = complete(late.state, "x", true);
      state = done(answer(state, read(state), [copy(2, "x")], 2).state, "m1", 2);
      const next = answer(state, read({ ...state, reach: 5n }), [copy(5, "x")], 5);
      expect(next.copies).toEqual([]);
    });

  test("stays heard of when the host puts it off, though the page on the way back ended before it", () => {
    let state = otherMailbox(started(copy(1, "x")), "m2");
    state = cut(answer(state, read(state), [], 1, { store: "m2", keep: ["x"] }).state);
    state = answer(state, read(state), [], 0, { keep: ["x"] }).state;
    expect(state).toMatchObject({ store: "m1", number: { seq: 0n }, reach: 0n });
    expect(read(reread(state))).toMatchObject({ mailbox_id: "m1", reach: 1n });
  });

  test("stays known once it is handled, so the mailbox that comes back does not give it again", () => {
    let state = otherMailbox(started(copy(1, "x")), "m2");
    state = answer(state, read(state), [copy(1, "x")], 1, { store: "m2", keep: ["x"] }).state;
    state = cut(done(complete(state, "x", true), "m2", 1));
    const back = answer(state, read(state), [copy(1, "x")], 1);
    expect(back.state.store).toBe("m1");
    expect(back.copies).toEqual([]);
    expect(standingPlace(back.state)).toEqual(spot(1));
  });
});
