import { describe, expect, test } from "bun:test";
import {
  ack,
  answerTo,
  comes,
  copy,
  currentReceipt,
  idle,
  known,
  list,
  page,
  Rig,
  reconnect,
  STORED,
  saveAll,
  session,
  withOptions,
  zero,
} from "../../test/native/session-bench";
import { heartbeatFence } from "../native/session";

const BOUND = 10_000;
const SHARE = 2_000;
const ends = (rig: Rig) =>
  rig
    .calls("list")
    .flatMap(({ request }) =>
      request.verb === "list" && "end" in request.request ? [request.request.list_id] : []
    );
const lists = (rig: Rig) => rig.calls("list").length - ends(rig).length;
const presences = (rig: Rig) => rig.acts.filter(({ kind }) => kind === "end-presence").length;
const signIn = (rig: Rig): Rig => {
  const mail = { ...known(), replaces_wanted: true };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
  expect(rig.last("list").request).toMatchObject({ request: { start: true, whole: false } });
  return rig;
};
const signingIn = (): Rig => signIn(idle());
const end = (rig: Rig): Rig => rig.event({ kind: "end", withinMs: BOUND }).run();
const named = (list_id: string) => ({ ...STORED, list: { ...list, list_id, list_seq: 2n } });
const later = (rig: Rig, call: number): Rig =>
  rig
    .event({
      kind: "answer",
      call,
      answer: { request_id: "x", refusal: { code: "unavailable", retry_after_ms: 1_000 } },
    })
    .run();
const nothingMore = (rig: Rig): void => {
  const count = lists(rig);
  for (const ms of [5_000, BOUND]) rig.advance(rig.now + ms);
  expect(lists(rig)).toBe(count);
};

describe("FO18: the end of a session waits for a sign-in that is out, and names the list of its answer", () => {
  const noList = { result: { status: "no_list", last_write: null } };
  const beforeAPage = (): Rig => {
    const rig = comes(idle(), copy(1));
    rig.event({ kind: "down" }).run();
    return rig.word("m1", "handled").event({ kind: "up" }).run();
  };

  test("an older list that is refused as too large does not end the wait for a sign-in that is out", () => {
    const rig = idle();
    const changes = ["X", "Y"].map((topic) => ({ id: topic, topic, kind: "unfollow" as const }));
    rig.event({ kind: "changes", changes }).run();
    const older = rig.last("list");
    comes(rig, copy(3));
    answerTo(rig, rig.last("mail"), { refusal: { code: "no_list" } });
    const mail = { ...known(), replaces_wanted: true };
    rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
    const newer = rig.advance(rig.now + 10_000).last("list");
    expect(newer.request).toMatchObject({ request: { start: true, whole: false } });
    answerTo(end(rig), older, { refusal: { code: "list_too_large" } });
    expect([presences(rig), ends(rig)]).toEqual([0, []]);
    answerTo(rig, newer, { result: named("new") });
    expect([presences(rig), ends(rig)]).toEqual([1, ["new"]]);
  });

  test("a follow that is out before the first page signs nothing in, so no receipt is waited for", () => {
    const rig = beforeAPage();
    rig.event({ kind: "changes", changes: [{ id: "x", topic: "X", kind: "follow" }] }).run();
    answerTo(rig, rig.last("mail"), { refusal: { code: "no_list" } });
    const receipts = rig.calls("receipt").length;
    expect([presences(end(rig)), ends(rig)]).toEqual([1, ["list1"]]);
    expect(rig.calls("receipt")).toHaveLength(receipts);
  });

  test("a sign-in that hears no_list after the host's word leaves no receipt to wait for before the first page", () => {
    const rig = signIn(beforeAPage());
    answerTo(rig, rig.last("mail"), { refusal: { code: "no_list" } });
    expect([presences(end(rig)), ends(rig)]).toEqual([0, []]);
    answerTo(rig, rig.last("list"), noList);
    expect([presences(rig), ends(rig)]).toEqual([1, ["list1"]]);
    nothingMore(rig);
  });

  const underNewRights = (isHandled = true): Rig => {
    const rig = comes(idle(), copy(1));
    rig.event({ kind: "rights" }).event({ kind: "up" }).run();
    if (isHandled) rig.word("m1", "handled");
    else rig.word("m1", "not-now");
    expect(rig.last("list").request).toMatchObject({ request: { start: false, whole: false } });
    expect(rig.state.attempts.map(({ kind }) => kind)).toEqual(["list"]);
    return rig;
  };

  for (const word of ["changed", "nothing", "a wait of a minute"] as const)
    test(`a sign-in for another log that hears ${word} holds back no further page that the receipt waits for`, () => {
      const rig = beforeAPage();
      const mail = { ...known(1n), log_id: "l2", list_seq: null };
      rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
      end(rig.answer("mail", page([], 0n, { more: true })));
      const standing = { ...list, log_id: "l2", list_seq: 2n };
      if (word === "changed")
        rig.answer("list", { status: "changed", context_id: "c", list: standing });
      if (word === "a wait of a minute")
        answerTo(rig, rig.last("list"), {
          refusal: { code: "unavailable", retry_after_ms: 60_000 },
        });
      const reads = rig.calls("mail").length;
      ack(rig).answer("mail", page([copy(1)]));
      expect([currentReceipt(rig).places.get(session)?.seq, presences(rig)]).toEqual([1n, 0]);
      expect(rig.calls("mail")).toHaveLength(reads);
    });

  test("a list for new rights that is out while a receipt waits for the first page: one read, the receipt and the end", () => {
    const rig = underNewRights();
    const reads = rig.calls("mail").length;
    const receipts = rig.calls("receipt").length;
    expect([presences(end(rig)), ends(rig)]).toEqual([0, []]);
    rig.answer("list", named("new"));
    expect(rig.calls("mail")).toHaveLength(reads + 1);
    rig.answer("mail", page([copy(1)]));
    expect(rig.calls("receipt")).toHaveLength(receipts + 1);
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
    expect([presences(rig), ends(rig)]).toEqual([0, []]);
    ack(rig);
    expect([presences(rig), ends(rig)]).toEqual([1, ["new"]]);
    expect(rig.calls("mail")).toHaveLength(reads + 1);
    nothingMore(rig);
  });

  test.each([
    { status: "changed", context_id: "c", list: { ...list, list_id: "new", list_seq: 2n } },
    { status: "no_list", last_write: null },
  ])("the end goes with another answer to that list, without a receipt: $status", (result) => {
    const rig = end(underNewRights());
    const receipts = rig.calls("receipt").length;
    rig.answer("list", result);
    expect([presences(rig), ends(rig)]).toEqual([1, [result.list?.list_id ?? "list1"]]);
    expect(rig.calls("receipt")).toHaveLength(receipts);
    nothingMore(rig);
  });

  test("the end goes near the end of the bound where that list has no answer", () => {
    const rig = end(underNewRights()).advance(BOUND - SHARE - 1);
    expect([presences(rig), ends(rig)]).toEqual([0, []]);
    rig.advance(BOUND - SHARE);
    expect([presences(rig), ends(rig)]).toEqual([1, ["list1"]]);
  });

  test("the end waits for no list for new rights where no receipt waits, nor for one that has not gone out", () => {
    expect(presences(end(underNewRights(false)))).toBe(1);
    const rig = comes(idle(), copy(1)).event({ kind: "rights" });
    const count = lists(rig.word("m1", "handled"));
    end(rig).event({ kind: "up" }).run();
    expect([presences(rig), ends(rig), lists(rig)]).toEqual([1, ["list1"], count]);
  });

  test("the first list of a program", () => {
    const rig = end(new Rig().event({ kind: "up" }).run());
    expect([presences(rig), ends(rig)]).toEqual([0, []]);
    rig.answer("list", named("new"));
    expect([presences(rig), ends(rig)]).toEqual([1, ["new"]]);
    nothingMore(rig);
  });

  test("a new sign-in, whose answer has another id", () => {
    const rig = end(signingIn());
    expect(ends(rig)).toEqual([]);
    rig.answer("list", named("new"));
    expect(ends(rig)).toEqual(["new"]);
  });

  test("a whole list that is answered no_list leaves the newest name, and no other list goes", () => {
    const rig = idle();
    rig.event({ kind: "changes", changes: [{ id: "x", topic: "X", kind: "follow" }] }).run();
    rig.answer("list", { status: "no_list", last_write: null });
    saveAll(rig);
    expect(rig.last("list").request).toMatchObject({ request: { start: true, whole: true } });
    end(rig);
    expect(ends(rig)).toEqual([]);
    rig.answer("list", { status: "no_list", last_write: null });
    expect([presences(rig), ends(rig)]).toEqual([1, ["list1"]]);
    nothingMore(rig);
  });

  test("another log takes the base away and leaves the newest name", () => {
    const rig = idle();
    const mail = { ...known(), log_id: "l2", list_seq: null, replaces_wanted: true };
    rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
    expect(rig.last("list").request).toMatchObject({ request: { start: true, base: null } });
    end(rig).answer("list", { status: "no_list", last_write: null });
    expect([presences(rig), ends(rig)]).toEqual([1, ["list1"]]);
    nothingMore(rig);
  });

  test("the answer to a try from before another log names it, though it settles nothing", () => {
    const rig = idle();
    saveAll(rig);
    rig.event({ kind: "changes", changes: [{ id: "a", topic: "T", kind: "follow" }] }).run();
    const { call } = rig.last("list");
    comes(rig, copy(1, { log_id: "l2" }));
    answerTo(rig, { call }, { result: named("other") });
    expect(rig.last("list").request).toMatchObject({ request: { start: true, base: null } });
    end(rig).advance(BOUND - SHARE + 1_000);
    expect(ends(rig)).toEqual(["other"]);
  });

  test("a changed that waits for the host names it, and the question holds nothing", () => {
    const rig = withOptions({
      changes: [],
      isNew: false,
      listWasAsked: true,
      savedList: { at: { logId: "l1", listSeq: 9n, write: list.write }, topics: ["T"] },
    });
    rig.event({ kind: "up" }).run();
    end(rig);
    rig.answer("list", {
      status: "changed",
      context_id: "c",
      list: { ...list, log_id: "l2", list_id: "other" },
    });
    expect(rig.state.follows.hostQuestion).toBeDefined();
    expect([presences(rig), ends(rig)]).toEqual([1, ["other"]]);
    expect(rig.acts.filter(({ kind }) => kind === "whole")).toEqual([]);
  });

  test("so it is where the question was open before the host's word", () => {
    const rig = idle();
    rig.event({ kind: "changes", changes: [{ id: "x", topic: "X", kind: "follow" }] }).run();
    rig.answer("list", {
      status: "changed",
      context_id: "c",
      list: { ...list, list_seq: 0n, list_id: "lower" },
    });
    expect(rig.state.follows.hostQuestion).toBeDefined();
    expect(ends(end(rig))).toEqual(["lower"]);
  });

  for (const savedList of [
    undefined,
    { at: { logId: "l1", listSeq: 9n, write: list.write }, topics: ["T"] },
  ])
    test(`without an answer until the bound only the presence ends, with a saved list: ${savedList !== undefined}`, () => {
      const options = { changes: [], isNew: false, ...(savedList ? { savedList } : {}) };
      const rig = end(withOptions(options).event({ kind: "up" }).run());
      const first = rig.last("list");
      const count = lists(rig);
      rig.advance(BOUND - SHARE - 1);
      expect([presences(rig), ends(rig), lists(rig)]).toEqual([0, [], count]);
      rig.advance(BOUND - SHARE);
      expect([presences(rig), ends(rig)]).toEqual([1, []]);
      rig
        .event({
          kind: "answer",
          call: first.call,
          answer: { request_id: "x", result: named("n") },
        })
        .run();
      expect(ends(rig)).toEqual([]);
      nothingMore(rig);
    });

  test("an answer that asks for another try ends the wait once no other try is out", () => {
    const only = end(signingIn());
    later(only, only.last("list").call);
    expect([presences(only), ends(only)]).toEqual([1, ["list1"]]);
    nothingMore(only);

    const rig = signingIn();
    const older = rig.last("list").call;
    rig.advance(30_000);
    const newer = rig.last("list").call;
    expect(newer).toBeGreaterThan(older);
    end(rig);
    later(rig, newer);
    expect([presences(rig), ends(rig)]).toEqual([0, []]);
    rig
      .event({ kind: "answer", call: older, answer: { request_id: "x", result: named("new") } })
      .run();
    expect([presences(rig), ends(rig)]).toEqual([1, ["new"]]);
  });

  test("the loss of the connection ends the wait too, and the next one brings the end alone", () => {
    const rig = end(signingIn());
    rig.event({ kind: "down" }).run();
    expect(presences(rig)).toBe(1);
    const count = lists(rig);
    rig.event({ kind: "up" }).run();
    expect([lists(rig), ends(rig)]).toEqual([count, ["list1"]]);
  });
});

test("rule 14: from the host's word on no change, repeat or sign-in goes out, and an ordinary list is not waited for", () => {
  const rig = idle();
  rig.event({ kind: "changes", changes: [{ id: "x", topic: "X", kind: "follow" }] }).run();
  end(rig);
  expect([presences(rig), ends(rig)]).toEqual([1, ["list1"]]);
  nothingMore(rig);

  const open = new Rig().start().answer("mail", page([]));
  reconnect(open);
  const count = lists(open);
  end(open);
  open.event({ kind: "changes", changes: [{ id: "y", topic: "Y", kind: "follow" }] }).run();
  open.advance(BOUND);
  expect(lists(open)).toBe(count);

  const unconfirmed = new Rig().start().answer("mail", page([copy(1)]));
  signIn(unconfirmed.word("m1", "handled"));
  end(unconfirmed);
  nothingMore(unconfirmed);
});

describe("rule 14: from the host's word on a heartbeat asks for no sign-in, so the receipt still goes", () => {
  const ending = (): Rig => {
    const rig = reconnect(
      new Rig()
        .start()
        .answer("mail", page([copy(1)]))
        .word("m1", "handled")
    );
    return end(rig);
  };
  const beat = (rig: Rig, change: object): Rig =>
    rig
      .event({
        kind: "heartbeat",
        fence: heartbeatFence(rig.state, rig.now),
        mail: { ...known(), ...change },
      })
      .run();

  for (const [what, change] of [
    ["wants the names", { replaces_wanted: true }],
    ["names another log", { log_id: "l2", list_seq: null }],
  ] as const)
    test(`one that ${what} comes while the first read is out`, () => {
      const rig = ending();
      const count = [lists(rig), rig.calls("receipt").length] as const;
      beat(rig, change);
      expect([presences(rig), ends(rig)]).toEqual([0, []]);
      rig.answer("mail", page([copy(1)]));
      expect(rig.calls("receipt")).toHaveLength(count[1] + 1);
      expect(presences(rig)).toBe(0);
      ack(rig);
      expect([presences(rig), ends(rig)]).toEqual([1, ["list1"]]);
      expect(lists(rig)).toBe(count[0]);
    });

  test("the page is lost, and another read brings it", () => {
    const rig = beat(ending(), { replaces_wanted: true });
    const reads = rig.calls("mail").length;
    rig.advance(rig.now + 6_000);
    expect(rig.calls("mail")).toHaveLength(reads + 1);
    ack(rig.answer("mail", page([copy(1)])));
    expect([presences(rig), ends(rig)]).toEqual([1, ["list1"]]);
  });

  test("a close still lets a heartbeat sign in", () => {
    const rig = new Rig()
      .start()
      .answer("mail", page([copy(1)]))
      .word("m1", "handled");
    reconnect(rig).event({ kind: "close", withinMs: BOUND }).run();
    const count = lists(rig);
    beat(rig, { replaces_wanted: true });
    expect(lists(rig)).toBe(count + 1);
  });
});

describe("rule 14: the end of a session waits for no receipt and no refusal whose pause ends after its presence has to end", () => {
  const WORDS = [
    { what: "a receipt", call: "receipt", word: "handled" },
    { what: "a refusal", call: "refuse", word: "never" },
  ] as const;
  const paused = ({ call, word }: (typeof WORDS)[number], retry_after_ms: number): Rig => {
    const rig = comes(idle(), copy(1));
    rig.word("m1", word);
    return answerTo(rig, rig.last(call), { refusal: { code: "unavailable", retry_after_ms } });
  };

  const PRESENCE = 2_000;

  test.each(WORDS)("$what can go only after that", (one) => {
    const rig = end(paused(one, BOUND - PRESENCE + 1));
    expect([presences(rig), ends(rig)]).toEqual([1, ["list1"]]);
  });

  test.each(WORDS)("$what goes just before it, or is out", (one) => {
    const rig = end(paused(one, BOUND - PRESENCE));
    expect([presences(rig), ends(rig)]).toEqual([0, []]);
    const count = rig.calls(one.call).length;
    rig.advance(rig.now + BOUND - PRESENCE);
    expect(rig.calls(one.call)).toHaveLength(count + 1);
    const open = comes(idle(), copy(1));
    open.word("m1", one.word);
    open.advance(open.now + 5_000).advance(open.now + 15_000);
    expect(open.last(one.call).call).toBeGreaterThan(0);
    end(open);
    expect([presences(open), ends(open)]).toEqual([0, []]);
  });

  test("what no receipt has named yet goes, though the repeat of a lower place waits beyond the bound", () => {
    const rig = comes(comes(idle(), copy(1)), copy(2));
    rig.word("m1", "handled");
    const lower = { mailbox_id: "m1", log_id: "l1", places: new Map([[session, zero]]) };
    rig.answer("receipt", lower);
    rig.advance(rig.now + 5_000).answer("receipt", lower);
    end(rig);
    const receipts = rig.calls("receipt").length;
    expect(presences(rig)).toBe(0);
    rig.word("m2", "handled");
    expect([rig.calls("receipt").length, presences(rig)]).toEqual([receipts + 1, 0]);
    ack(rig);
    expect([presences(rig), ends(rig)]).toEqual([1, ["list1"]]);
  });

  test("a new connection lets a repeat go at once, so the end waits for it", () => {
    const rig = comes(idle(), copy(1));
    rig.word("m1", "handled");
    rig
      .advance(rig.now + 5_000)
      .advance(rig.now + 15_000)
      .event({ kind: "down" })
      .run();
    end(rig);
    expect(presences(rig)).toBe(0);
  });
});

describe("rule 14: while the end waits, a receipt and a refusal go once more a second before the presence has to end", () => {
  const WORDS = [
    { what: "a receipt", verb: "receipt", word: "handled" },
    { what: "a refusal", verb: "refuse", word: "never" },
  ] as const;
  type Word = (typeof WORDS)[number];
  const countBefore = ({ verb }: Word): number => idle().calls(verb).length;
  const SEND_AT = BOUND - SHARE;
  const unread = (rig: Rig, { verb }: Word): Rig =>
    rig.event({ kind: "malformed", call: rig.last(verb).call }).run();
  const answered = (rig: Rig, { verb }: Word): Rig =>
    ack(verb === "receipt" ? rig : rig.answer("refuse", { status: "refused" }));
  const said = (one: Word, withinMs = BOUND, at = 0): Rig => {
    const rig = comes(idle(), copy(1));
    rig.event({ kind: "end", withinMs }).run();
    return rig.advance(at).word("m1", one.word);
  };

  test.each(WORDS)("$what whose answer cannot be read, and its next try is answered", (one) => {
    const rig = unread(said(one, BOUND, 4_000), one);
    const count = rig.calls(one.verb).length;
    expect(presences(rig)).toBe(0);
    rig.advance(SEND_AT - 1_001);
    expect([rig.calls(one.verb).length, presences(rig)]).toEqual([count, 0]);
    rig.advance(SEND_AT - 1_000);
    expect([rig.calls(one.verb).length, presences(rig)]).toEqual([count + 1, 0]);
    answered(rig, one);
    expect([rig.now, presences(rig)]).toEqual([SEND_AT - 1_000, 1]);
  });

  test.each(WORDS)("$what goes only once more, though that answer cannot be read either", (one) => {
    const rig = unread(said(one, BOUND, 4_000), one).advance(SEND_AT - 1_000);
    const count = rig.calls(one.verb).length;
    unread(rig, one);
    expect([rig.calls(one.verb).length, presences(rig)]).toEqual([count, 1]);
  });

  test.each(WORDS)("$what whose pause has begun before the host's word to end", (one) => {
    const rig = comes(idle(), copy(1)).word("m1", one.word);
    unread(rig.advance(5_000), one);
    const count = rig.calls(one.verb).length;
    end(rig);
    expect(presences(rig)).toBe(0);
    rig.advance(5_000 + SEND_AT - 1_000);
    expect(rig.calls(one.verb)).toHaveLength(count + 1);
  });

  test.each(WORDS)("$what does not go again before the time that the service has named", (one) => {
    const rig = comes(idle(), copy(1)).word("m1", one.word);
    const first = rig.last(one.verb);
    rig.advance(5_000);
    const refusal = { code: "unavailable", retry_after_ms: SEND_AT + 1 } as const;
    end(answerTo(rig, first, { refusal }));
    const count = rig.calls(one.verb).length;
    expect(presences(rig)).toBe(0);
    unread(rig, one);
    expect([rig.calls(one.verb).length, presences(rig)]).toEqual([count, 1]);
  });

  test("but a receipt that is answered with a lower place holds up no end", () => {
    const rig = said(WORDS[0], BOUND, 4_000);
    const count = rig.calls("receipt").length;
    rig.answer("receipt", { mailbox_id: "m1", log_id: "l1", places: new Map([[session, zero]]) });
    expect([rig.now, rig.calls("receipt").length, presences(rig)]).toEqual([4_000, count, 1]);
  });

  test.each(WORDS)("$what does not go again without a pause where the bound is short", (one) => {
    const rig = unread(said(one, SHARE + 1_000 + 249), one);
    expect([rig.calls(one.verb).length - countBefore(one), presences(rig)]).toEqual([1, 1]);
    const longer = unread(said(one, SHARE + 1_000 + 250), one);
    expect(presences(longer)).toBe(0);
    longer.advance(250);
    expect(longer.calls(one.verb).length - countBefore(one)).toBe(2);
  });
});
