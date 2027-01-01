import { describe, expect, test } from "bun:test";
import {
  answer,
  ask,
  askNow,
  confirmed,
  copy,
  free,
  gate,
  mailOf,
  mailPage,
  numberOf,
  ready,
  spot,
  started,
  take,
  wanted,
  withWait,
} from "../../test/native/mailbox-bench";
import {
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
  reread,
  sendPlace,
  standingPlace,
} from "../native/mailbox";

const firstHandledSecondOpen = (): Mailbox =>
  confirmed(complete(started(copy(1, "a"), copy(2, "b")), "a", true), spot(1));

test("rule 4: a service whose place went back is told the library's own place again", () => {
  const state = confirmed(firstHandledSecondOpen(), spot(0));
  expect(place(state)).toEqual(spot(1));
  expect(isSafe(state, [], new Map(), spot(1))).toBe(true);
  expect(place(complete(state, "b", true))).toEqual(spot(2));
});

test("rule 4: another program's higher place ends no copy that the host still has", () => {
  let state = confirmed(firstHandledSecondOpen(), spot(2));
  expect(place(state)).toBeUndefined();
  expect(isSafe(state, [], new Map(), spot(2))).toBe(false);
  state = complete(state, "b", true);
  expect(numberOf(state, "b")).toBe(2n);
  expect(isSafe(state, [], new Map(), spot(2))).toBe(true);
  expect(confirmed(state, spot(2)).identities.has("b")).toBe(false);
});

test("rule 1: a copy that comes to light below the library's own place holds it back", () => {
  let state = confirmed(complete(started(copy(2, "b")), "b", true), spot(2));
  state = confirmed(state, spot(0));
  state = cut(state);
  const next = answer(ask(state), [copy(1, "hidden")], 2);
  expect(next.copies.map(({ message_id }) => message_id)).toEqual(["hidden"]);
  expect(place(next.state)).toBeUndefined();
});

test("rule 3: a new reading reaches the highest copy that it dropped, past a page that ends earlier", () => {
  let state = cut(started(copy(1, "a"), copy(2, "b")));
  expect(wanted(state, free)?.reach).toBe(2n);
  state = answer(ask(state), [copy(1, "a")], 1, { keep: ["a", "b"] }).state;
  state = reread(state);
  expect(wanted(state, free)?.reach).toBe(2n);
  state = answer(ask(state), [copy(1, "a")], 1, { keep: ["a"] }).state;
  expect(wanted(state, free)?.reach).toBe(2n);
});

test("rule 1: a live copy that is not taken still raises the number of a handled message", () => {
  let state = complete(started(copy(1, "x"), copy(2, "y")), "x", true);
  const live = isNext(
    state,
    { mailbox_id: "m1", copy: copy(3, "x") },
    { ...gate, isKnown: true, hasWaiting: true }
  );
  expect(live.kind).toBe("read");
  expect(live.state.number.seq).toBe(2n);
  state = confirmed(live.state, spot(1));
  const next = answer(ask(state), [copy(3, "x")], 3, { keep: ["y"] });
  expect(next.copies).toEqual([]);
});

test("rule 1: a live copy that is not taken raises the number of a message that the host still has", () => {
  let state = started(copy(1, "x"), copy(2, "y"));
  state = isNext(
    state,
    { mailbox_id: "m1", copy: copy(3, "x") },
    { ...gate, isKnown: true, hasWaiting: true }
  ).state;
  state = confirmed(complete(state, "x", true), spot(1));
  const next = answer(ask(state), [copy(3, "x")], 3, { keep: ["y"] });
  expect(next.copies).toEqual([]);
});

test("rule 1: another program's higher place hides no unread copy that a later page brings", () => {
  let state = started(copy(1, "a"));
  state = confirmed(complete(state, "a", true), spot(3));
  state = isNext(
    state,
    { mailbox_id: "m1", copy: copy(4, "d") },
    { ...gate, hasWaiting: true }
  ).state;
  const next = answer(ask(state), [copy(2, "b"), copy(3, "c"), copy(4, "d")], 4);
  expect(next.copies.map(({ message_id }) => message_id)).toEqual(["b", "c", "d"]);
});

test("rule 5: an unread copy in a numbered page below the answered place leaves that place answered", () => {
  let state = complete(started(copy(1, "x")), "x", true);
  state = confirmed(state, spot(2));
  state = answer(ask({ ...state, reach: 2n }), [copy(2, "y")], 2).state;
  expect(place(state)).toBeUndefined();
  state = complete(state, "y", true);
  expect(place(state)).toBeUndefined();
});

test("rule 4: what is handled behind an open copy still counts once that one is finished", () => {
  let state = started(copy(1, "a"), copy(2, "b"), copy(3, "c"));
  state = confirmed(complete(state, "b", true), spot(2));
  state = confirmed(complete(state, "a", true), spot(0));
  expect(place(state)).toEqual(spot(2));
});

test("rule 4: a live copy that is open leaves the end of the page before it as the place", () => {
  let state = confirmed(started(), spot(0));
  state = answer(ask({ ...state, reach: 5n }), [copy(3, "c")], 5).state;
  state = isNext(state, { mailbox_id: "m1", copy: copy(6, "f") }, gate).state;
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
    { ...gate, hasWaiting: true }
  ).state;
  state = answer(ask(state), [copy(3, "x")], 3, { keep: ["x"] }).state;
  state = cut(state);
  const first = answer(ask(state), [copy(1, "x")], 1);
  expect(first.copies).toHaveLength(1);
  state = confirmed(complete(first.state, "x", true), spot(1));
  expect(answer(ask(state), [copy(3, "x")], 3).copies).toEqual([]);
});

test("LV7: a first page of another mailbox than the one heard since asks once more, without a number", () => {
  const { state: asked, call } = ask(newMailbox("s"));
  let state = isNext(asked, { mailbox_id: "m2", copy: copy(3, "x") }, gate).state;
  const late = answer({ state, call }, [], 0, { store: "m1" });
  expect(late.kind).toBe("stale");
  state = late.state;
  expect(state).toMatchObject({ store: "m2", reach: 3n });
  const again = ask(state);
  expect(again.call.after.size).toBe(0);
  expect(again.call.mailbox_id).toBeUndefined();
  for (const [store, reach] of [
    ["m1", 0n],
    ["m2", 3n],
  ] as const) {
    const next = answer(again, [], 1, { store });
    expect(next.kind).toBe("page");
    expect(next.state).toMatchObject({ store, reach });
    expect(next.state.otherStores).toBeUndefined();
  }
});

test("LV7: the page of the first read's second try that names another mailbox than the first page asks once more", () => {
  const first = ask(newMailbox("s"));
  const second = ask(first.state);
  const one = answer({ ...first, state: second.state }, [copy(1, "x")], 1, { store: "m1" }).state;
  const two = answer({ ...second, state: one }, [], 0, { store: "m2" });
  expect(two).toMatchObject({ kind: "stale", copies: [] });
  expect(wanted(two.state, free)).toBeDefined();
  const again = ask(two.state);
  expect(again.call.after.size).toBe(0);
  expect(again.call.mailbox_id).toBeUndefined();
  for (const store of ["m1", "m2"]) {
    const next = answer(again, [], 1, { store }).state;
    expect(next.store).toBe(store);
    expect(next.otherStores).toBeUndefined();
  }
});

test("LV7: two tries of a read that named no mailbox bring pages of two, though the mailbox was known before", () => {
  const first = ask(otherMailbox(newMailbox("s"), "m1"));
  const second = ask(first.state);
  expect(second.call.mailbox_id).toBeUndefined();
  const one = answer({ ...first, state: second.state }, [], 0, { store: "m1" }).state;
  const same = answer({ ...second, state: one }, [], 0, { store: "m1" });
  expect(same.kind).toBe("stale");
  expect(mailOf(same.state)).toEqual(mailOf(one));
  const two = answer({ ...second, state: one }, [copy(1, "x")], 1, { store: "m2" });
  expect(two).toMatchObject({ kind: "stale", copies: [] });
  const again = wanted(two.state, free);
  expect(again).toEqual({ why: "mailbox", after: new Map() });
  expect(answer(ask(two.state), [copy(1, "x")], 1, { store: "m2" }).state.store).toBe("m2");
});

test("LV7: a mailbox that one page named is still asked for after another page has moved to a third", () => {
  const first = ask(newMailbox("s"));
  const second = ask(otherMailbox(first.state, "m1"));
  const named = answer({ ...first, state: second.state }, [], 0, { store: "m2" }).state;
  const moved = answer({ ...second, state: named }, [copy(1, "x")], 1, { store: "m3" }).state;
  expect(moved.store).toBe("m3");
  expect(wanted(moved, free)).toEqual({ why: "mailbox", after: new Map() });
  for (const store of ["m2", "m3"]) {
    const settled = answer(ask(moved), [], 1, { store }).state;
    expect([settled.store, settled.otherStores]).toEqual([store, undefined]);
  }
  expect(otherMailbox(named, "m2").otherStores).toBeUndefined();
});

test("LV7: the second try of a read that named no mailbox asks once more for a third one, and not for one that was left", () => {
  const first = ask(otherMailbox(newMailbox("s"), "m1"));
  const second = ask(first.state);
  const moved = answer({ ...first, state: second.state }, [], 0, { store: "m2" }).state;
  expect(moved.store).toBe("m2");
  const third = answer({ ...second, state: moved }, [copy(1, "x")], 1, { store: "m3" });
  expect(third).toMatchObject({ kind: "stale", copies: [] });
  const again = wanted(third.state, free);
  expect(again).toEqual({ why: "mailbox", after: new Map() });
  expect(answer(ask(third.state), [], 0, { store: "m3" }).state.store).toBe("m3");
  const left = answer({ ...second, state: moved }, [copy(1, "x")], 1, { store: "m1" });
  expect(wanted(left.state, free)).toBeUndefined();
});

test("rule 4: a handled message that the first page shows again is confirmed again before it is forgotten", () => {
  let state = started(copy(1, "x"), copy(2, "y"));
  state = complete(complete(state, "x", true), "y", true);
  state = cut(confirmed(askNow(state).state, spot(2)));
  state = answer(ask(state), [copy(2, "y"), copy(3, "z")], 3).state;
  expect(place(state)).toEqual(spot(2));
  expect(state.identities.get("y")?.completed).toBe("host");
  expect(place(complete(state, "z", true))).toEqual(spot(3));
});

test("rule 13: a numbered page at the own place gives that number the name of the restored log", () => {
  const state = complete(started(copy(1, "x")), "x", true);
  const through = spot(1, 4, "l2");
  const next = take(askNow(state), mailPage([], through, { log_id: "l2" })).state;
  expect(standingPlace(next)).toEqual(through);
  expect(isSafe(next, [], new Map(), standingPlace(next))).toBe(true);
  expect(next.number).toEqual(through);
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
    const next = confirmed(handledTo(state, 4), spot(1));
    expect(place(next)).toEqual(spot(4));
    expect(isPlaceNew(next)).toBe(true);
  });

  test("HB12: answered lower, the sent place is owed and not new, and a handled copy behind it is", () => {
    let state = confirmed(sendPlace(handledTo(four(), 2), spot(2)), spot(1));
    expect(place(state)).toEqual(spot(2));
    expect(isPlaceNew(state)).toBe(false);
    state = handledTo(state, 3);
    expect(isPlaceNew(state)).toBe(true);
    state = confirmed(sendPlace(state, spot(3)), spot(1));
    expect(place(state)).toEqual(spot(3));
    expect(isPlaceNew(state)).toBe(false);
  });

  test("HB12: an answered place above the own one leaves nothing to send, and an open copy no place", () => {
    const state = handledTo(four(), 3);
    expect(isPlaceNew(confirmed(state, spot(4)))).toBe(false);
    expect(isPlaceNew(four())).toBe(false);
  });

  test("a receipt that names no place, or a lower one, takes nothing back", () => {
    const sent = sendPlace(handledTo(four(), 2), spot(2));
    for (const lower of [undefined, spot(1)])
      expect(isPlaceNew(confirmed(sendPlace(sent, lower), spot(0)))).toBe(false);
  });

  test("it outlives a new reading, and ends with the connection and with the mailbox", () => {
    const sent = sendPlace(handledTo(four(), 2), spot(2));
    for (const [begin, isNew] of [
      [reread, false],
      [cut, true],
    ] as const) {
      const state = confirmed(answer(ask(begin(sent)), [copy(3, "m3")], 3).state, spot(1));
      expect(place(state)).toEqual(spot(2));
      expect(isPlaceNew(state)).toBe(isNew);
    }
    let other = otherMailbox(sent, "m2");
    other = answer(ask(other), [copy(1, "n1")], 1, { store: "m2" }).state;
    expect(isPlaceNew(complete(other, "n1", true))).toBe(true);
  });
});

describe("rule 3: after a recovery one read goes, although nothing is unread", () => {
  const idle = (): Mailbox => started(copy(1, "a"));

  test("FO5: it asks from the library's own number, until its page has come", () => {
    expect(wanted(idle(), free)).toBeUndefined();
    let state = outdateReads(idle());
    const after = new Map([["s", 1n]]);
    expect(wanted(state, free)).toEqual({ why: "recovery", mailbox_id: "m1", after });
    state = answer(ask(state), [], 1).state;
    expect(wanted(state, free)).toBeUndefined();
  });

  test("a page that was asked for before the recovery does not settle it", () => {
    const early = ask({ ...idle(), reach: 2n });
    const late = answer({ ...early, state: outdateReads(early.state) }, [copy(2, "b")], 2);
    expect(late.kind).toBe("stale");
    expect(wanted(late.state, free)?.after).toEqual(new Map([["s", 1n]]));
  });

  test("it waits for the service's own wait", () => {
    const held = withWait(outdateReads(idle()), 10);
    expect(wanted(held, free)).toBeUndefined();
    expect(wanted(held, { ...free, now: 10 })).toBeDefined();
  });

  test("the first page of a new connection settles it too", () => {
    let state = cut(outdateReads(idle()));
    state = answer(ask(state), [], 1, { keep: ["a"] }).state;
    expect(wanted(state, free)).toBeUndefined();
  });
});

for (const isDone of [false, true])
  test(`the own place stays below a copy that the host has open, also after a way over another mailbox${isDone ? ", and passes it once the host is done" : ""}`, () => {
    const open = complete(started(copy(1, "x"), copy(2, "y")), "y", true);
    const moved = otherMailbox(open, "m2");
    expect(moved.leftStores.get("m1")?.map(({ message_id }) => message_id)).toEqual(["x"]);
    const asked = ask(moved);
    const away = isDone ? complete(asked.state, "x", true) : asked.state;
    const back = answer({ ...asked, state: away }, [], 1, { store: "m1", keep: ["x"] }).state;
    expect(back.store).toBe("m1");
    expect(place(back)?.seq).toBe(isDone ? 1n : undefined);
    expect(place(complete(back, "x", true))?.seq).toBe(1n);
  });

for (const isAlone of [true, false])
  test(`rule 4: a copy that comes to light at the own place leaves the end of what was finished before it, with nothing finished since the answer: ${isAlone}`, () => {
    let state = complete(started(copy(1, "a"), ...(isAlone ? [] : [copy(2, "b")])), "a", true);
    state = confirmed(isAlone ? state : complete(state, "b", true), spot(1));
    state = answer(ask({ ...state, reach: 3n }), [], 3).state;
    expect(standingPlace(state)).toEqual(spot(3));
    state = answer(ask(cut(state)), [copy(3, "c")], 3).state;
    expect(standingPlace(state)).toEqual(spot(isAlone ? 1 : 2));
    expect(standingPlace(complete(state, "c", true))).toEqual(spot(3));
  });

test("rule 4: another program's place does not stand in for the own one when a copy comes to light there", () => {
  let state = confirmed(complete(started(copy(1, "a")), "a", true), spot(1));
  const { state: asked, call } = ask({ ...state, reach: 3n });
  state = confirmed(answer({ state: ask(asked).state, call }, [], 3).state, spot(4));
  state = answer(ask(cut(state)), [copy(3, "c")], 3).state;
  expect(standingPlace(state)).toEqual(spot(1));
});

describe("rule 1: a message that the host has from a mailbox that was left", () => {
  const done = (state: Mailbox, store: string, place: number): Mailbox =>
    confirmed(sendPlace(state, spot(place)), spot(place), [], store);

  for (const stores of [["m2"], ["m2", "m3"]])
    test(`keeps each number that is named for it on the way back, after ${stores.length} other mailboxes`, () => {
      let state = started(copy(1, "x"));
      for (const store of stores) {
        state = otherMailbox(state, store);
        state = answer(ask(state), [], 1, { store, keep: ["x"] }).state;
      }
      state = answer(ask(cut(state)), [], 1, { keep: ["x"] }).state;
      expect(state.store).toBe("m1");
      const early = ask({ ...state, reach: 5n });
      const old = { ...early, state: outdateReads(early.state) };
      const late = answer(old, [copy(5, "x")], 5, { keep: ["x"] });
      expect(late.kind).toBe("stale");
      state = complete(late.state, "x", true);
      state = done(answer(ask(state), [copy(2, "x")], 2).state, "m1", 2);
      const next = answer(ask({ ...state, reach: 5n }), [copy(5, "x")], 5);
      expect(next.copies).toEqual([]);
    });

  test("stays heard of when the host puts it off, though the page on the way back ended before it", () => {
    let state = otherMailbox(started(copy(1, "x")), "m2");
    state = cut(answer(ask(state), [], 1, { store: "m2", keep: ["x"] }).state);
    state = answer(ask(state), [], 0, { keep: ["x"] }).state;
    expect(state).toMatchObject({ store: "m1", number: { seq: 0n }, reach: 0n });
    expect(wanted(reread(state), free)).toMatchObject({ mailbox_id: "m1", reach: 1n });
  });

  test("stays known once it is handled, so the mailbox that comes back does not give it again", () => {
    let state = otherMailbox(started(copy(1, "x")), "m2");
    state = answer(ask(state), [copy(1, "x")], 1, { store: "m2", keep: ["x"] }).state;
    state = cut(done(complete(state, "x", true), "m2", 1));
    const back = answer(ask(state), [copy(1, "x")], 1);
    expect(back.state.store).toBe("m1");
    expect(back.copies).toEqual([]);
    expect(standingPlace(back.state)).toEqual(spot(1));
  });
});

test("rule 5: a lower answered place is the service's, and no receipt names it as the library's own", () => {
  const state = answer(ask(cut(confirmed(ready(), spot(0, 0)))), [copy(1)], 40).state;
  expect(standingPlace(state)).toBeUndefined();
  expect(standingPlace(complete(state, "m1", true))).toEqual(spot(40));
});

test("a page of another mailbox than its read named cannot be read: nothing of it counts", () => {
  const late = answer(ask({ ...ready(), reach: 41n }), [copy(41, "x")], 41, { store: "m2" });
  expect(late).toMatchObject({ kind: "unreadable", copies: [] });
  const { pages, reads, tries, ...left } = late.state;
  expect(left).toEqual(expect.objectContaining({ store: "m1", number: spot(40), reach: 41n }));
  expect(wanted(late.state, free)?.mailbox_id).toBe("m1");
});
