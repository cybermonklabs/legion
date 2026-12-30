import { describe, expect, test } from "bun:test";
import { gapIdOf } from "../../test/native/hex-id";
import type { SessionMailPageGap } from "@legion/contracts/envoy-native";
import { copy, gap, MailboxRun, spot } from "../../test/native/mailbox-bench";
import { isSafe } from "../native/mailbox";

const both = [copy(1, "a"), copy(2, "b")];

/** The host has both messages from the connection before, has handled the first, and the receipt for it is out. */
function restored(gaps: readonly SessionMailPageGap[] = []) {
  const run = new MailboxRun();
  run.reads(both, 2, { gaps });
  for (const one of gaps) run.saves(one);
  run.connects();
  run.reads(both, 2, { gaps });
  run.handles("a");
  const receipt = run.sends();
  expect(receipt).toMatchObject({ place: 1n, gaps: gaps.map(gapIdOf) });
  return { run, receipt };
}

function reconnected(run: MailboxRun): readonly string[] {
  run.connects();
  run.reads(both, 2);
  return run.given;
}

describe("RD14: after a restore of the session records the host gets message 1 once", () => {
  test("first run: the page that shows 1 comes after the receipt's answer, and the receipt goes once more", () => {
    const { run, receipt } = restored();
    run.putsOff("b");
    const read = run.asks();
    run.isConfirmed(receipt);
    expect(run.sends()).toBeUndefined();
    run.isAnswered(read, both, 2);
    expect(run.sends()?.place).toBe(1n);
    expect(reconnected(run)).toEqual(["a", "b", "b"]);
  });

  test("second run: the page that shows 1 comes before the receipt's answer, and the receipt goes once more", () => {
    const { run, receipt } = restored();
    run.putsOff("b");
    run.isAnswered(run.asks(), both, 2);
    run.isConfirmed(receipt);
    expect(run.sends()?.place).toBe(1n);
    expect(reconnected(run)).toEqual(["a", "b", "b"]);
  });

  test("third run: only the dropped page of the second try shows 1, before the receipt's answer", () => {
    const { run, receipt } = restored();
    run.putsOff("b");
    const [first, second] = [run.asks(), run.asks()];
    run.isAnswered(first, [copy(2, "b")], 2);
    expect(run.isAnswered(second, both, 2).copies).toEqual([]);
    run.isConfirmed(receipt);
    expect(run.sends()?.place).toBe(1n);
    expect(reconnected(run)).toEqual(["a", "b", "b"]);
  });

  test("fourth run: the receipt is answered between the pages of the two tries", () => {
    const { run, receipt } = restored();
    run.putsOff("b");
    const [first, second] = [run.asks(), run.asks()];
    run.isAnswered(first, [copy(2, "b")], 2);
    run.isConfirmed(receipt);
    expect(run.isAnswered(second, both, 2).copies).toEqual([]);
    expect(run.sends()?.place).toBe(1n);
    run.beats(3);
    run.reads([copy(3, "c")], 3);
    expect(reconnected(run)).toEqual(["a", "b", "b", "c"]);
  });

  test("fifth run: the receipt is answered while the read from the start is owed and not out yet", () => {
    const { run, receipt } = restored();
    run.putsOff("b");
    run.isConfirmed(receipt);
    run.isAnswered(run.asks(), both, 2);
    expect(run.sends()?.place).toBe(1n);
    expect(reconnected(run)).toEqual(["a", "b", "b"]);
  });

  test("a message that is hidden below the first copy of such a page is not given again when it comes to light", () => {
    const run = new MailboxRun();
    const three = [...both, copy(3, "c")];
    run.reads(three, 3);
    for (const id of ["a", "b"]) run.handles(id);
    const receipt = run.sends();
    run.putsOff("c");
    const read = run.asks();
    run.isConfirmed(receipt);
    run.isAnswered(read, three.slice(1), 3);
    expect(run.sends()?.place).toBe(2n);
    run.connects();
    run.reads(three, 3);
    expect(run.given).toEqual(["a", "b", "c", "c"]);
  });

  test("sixth run: only the dropped page of a first read's second try shows message 1 as 3 and as 4", () => {
    const run = new MailboxRun();
    const [older, newer] = [run.asks(), run.asks()];
    run.isAnswered(older, [], 1, { more: true });
    expect(run.isAnswered(newer, [copy(3, "a"), copy(4, "a")], 4).copies).toEqual([]);
    run.reads([copy(3, "a")], 3, { more: true });
    run.handles("a");
    run.isConfirmed(run.sends());
    run.reads([copy(4, "a")], 4);
    expect(run.given).toEqual(["a"]);
  });

  test("sixth run, once more: a page that is dropped because of a no_list shows them", () => {
    const run = new MailboxRun();
    run.reads([], 1);
    run.beats(4);
    const early = run.asks();
    run.recovers();
    expect(run.isAnswered(early, [copy(3, "a"), copy(4, "a")], 4).copies).toEqual([]);
    run.reads([copy(3, "a")], 3, { more: true });
    run.handles("a");
    run.isConfirmed(run.sends());
    run.reads([copy(4, "a")], 4);
    expect(run.given).toEqual(["a"]);
  });

  test("rule 1: a page from before a reset shows the higher number of a message that comes again", () => {
    const run = new MailboxRun();
    run.reads([copy(1, "b")], 1);
    run.connects();
    run.reads([copy(1, "b")], 1);
    run.beats(3);
    const early = run.asks();
    run.putsOff("b");
    run.isAnswered(early, [copy(2, "a"), copy(3, "a")], 3);
    run.reads([copy(1, "b"), copy(2, "a")], 2, { more: true });
    for (const id of ["b", "a"]) run.handles(id);
    run.isConfirmed(run.sends());
    run.reads([copy(3, "a")], 3);
    expect(run.given).toEqual(["b", "b", "a"]);
  });

  test("rule 1: a first page that passes a number without showing it leaves what was heard live of it", () => {
    const run = new MailboxRun();
    run.reads([copy(1, "a")], 1);
    expect(run.hears(copy(3, "b"))).toBe("read");
    run.connects();
    run.reads([copy(1, "a")], 3);
    run.connects();
    run.reads([copy(1, "a"), copy(2, "b")], 2);
    run.handles("a");
    run.handles("b");
    run.isConfirmed(run.sends());
    run.beats(3);
    run.reads([copy(3, "b")], 3);
    expect(run.given).toEqual(["a", "b"]);
    expect(run.sends()?.place).toBe(3n);
  });

  test("rule 1: a page from before a move shows the higher number in the mailbox that comes back", () => {
    const run = new MailboxRun();
    run.reads([], 1);
    run.beats(3);
    const early = run.asks();
    run.names("m2");
    run.isAnswered(early, [copy(2, "a"), copy(3, "a")], 3);
    run.reads([copy(2, "a")], 2, { more: true });
    expect(run.state.store).toBe("m1");
    run.handles("a");
    run.isConfirmed(run.sends());
    run.reads([copy(3, "a")], 3);
    expect(run.given).toEqual(["a"]);
  });

  for (const isNewerFirst of [true, false])
    test(`seventh run: one try reads to 5 and says more, the other ends at 3, and the next read goes after 5; the one with 5 comes first: ${isNewerFirst}`, () => {
      const run = new MailboxRun();
      run.reads([], 0);
      const [older, newer] = [run.asks({ gaps: true }), run.asks({ gaps: true })];
      const long = isNewerFirst ? newer : older;
      const short = isNewerFirst ? older : newer;
      const five = [1, 2, 3, 4, 5].map((seq) => copy(seq));
      run.isAnswered(long, five, 5, { more: true });
      run.isAnswered(short, five.slice(0, 3), 3);
      expect(run.isReadDue()).toBe(true);
      expect(run.asks().after).toEqual(new Map([["s", 5n]]));
      expect(run.given).toEqual(["m1", "m2", "m3", "m4", "m5"]);
    });

  test("eighth run: the higher number was heard before a live copy named another mailbox", () => {
    const run = new MailboxRun();
    run.reads([copy(1, "a"), copy(2, "a")], 2);
    expect(run.hears(copy(7, "z"), "m0")).toBe("mailbox");
    run.reads([copy(1, "a")], 1, { retry_after_ms: 1000 });
    expect(run.state.store).toBe("m1");
    run.handles("a");
    run.isConfirmed(run.sends());
    run.now = 1000;
    run.reads([copy(2, "a")], 2);
    expect(run.given).toEqual(["a"]);
  });

  describe("ninth run: the host hears of the gap once, and a second receipt names it", () => {
    const went: SessionMailPageGap = { ...gap, kind: "went_to", to: "s2" };
    const named = { gaps: [went] };

    test("the page names it before the receipt is answered", () => {
      const { run, receipt } = restored([went]);
      run.putsOff("b");
      run.isAnswered(run.asks(), both, 2, named);
      run.isConfirmed(receipt);
      expect(run.sends()?.gaps).toEqual([gapIdOf(went)]);
      run.connects();
      run.reads(both, 2, named);
      expect(run.told).toEqual([went]);
    });

    test("the page names it after that, and its read was on its way by then", () => {
      const { run, receipt } = restored([went]);
      run.putsOff("b");
      const read = run.asks();
      run.isConfirmed(receipt);
      run.isAnswered(read, both, 2, named);
      expect(run.told).toEqual([went]);
      expect(run.sends()?.gaps).toEqual([gapIdOf(went)]);
    });

    for (const isLast of [true, false])
      test(`the dropped page of the second try names it, ${isLast ? "and the receipt is answered last" : "after the receipt's answer"}`, () => {
        const { run, receipt } = restored([went]);
        run.putsOff("b");
        const [first, second] = [run.asks(), run.asks()];
        run.isAnswered(first, [copy(2, "b")], 2);
        if (!isLast) run.isConfirmed(receipt);
        run.isAnswered(second, both, 2, named);
        if (isLast) run.isConfirmed(receipt);
        expect(run.told).toEqual([went]);
        expect(run.sends()?.gaps).toEqual([gapIdOf(went)]);
      });

    test("the read was only owed when the receipt was answered: one from the start", () => {
      const { run, receipt } = restored([went]);
      run.putsOff("b");
      run.isConfirmed(receipt);
      run.isAnswered(run.asks(), both, 2, named);
      expect(run.told).toEqual([went]);
      expect(run.sends()?.gaps).toEqual([gapIdOf(went)]);
    });

    test("the read was only owed when the receipt was answered: one for a higher number", () => {
      const { run, receipt } = restored([went]);
      run.beats(3);
      run.isConfirmed(receipt);
      run.isAnswered(run.asks(), [copy(3, "c")], 3, named);
      expect(run.told).toEqual([went]);
      expect(run.sends()?.gaps).toEqual([gapIdOf(went)]);
    });

    test("a page without a place for this mailbox names it before the receipt is answered", () => {
      const { run, receipt } = restored([went]);
      run.beats(3);
      run.isAnswered(run.asks(), [], 0, { ...named, through: new Map(), retry_after_ms: 1000 });
      run.isConfirmed(receipt);
      expect(run.sends()?.gaps).toEqual([gapIdOf(went)]);
      expect(run.told).toEqual([went]);
    });
  });
});

describe("rule 11: a wait that a page names is never shortened", () => {
  for (const ms of [undefined, 1000])
    test(`the page of the other try comes after it ${ms === undefined ? "without a wait" : "with a shorter one"}`, () => {
      const run = new MailboxRun();
      run.reads([], 1);
      const [first, second] = [run.asks({ gaps: true }), run.asks({ gaps: true })];
      run.isAnswered(second, [], 1, { retry_after_ms: 20_000 });
      run.isAnswered(first, [], 1, ms === undefined ? {} : { retry_after_ms: ms });
      run.now = 19_999;
      expect(run.isReadDue()).toBe(false);
      expect(run.hears(copy(2, "b"))).toBe("read");
      run.now = 20_000;
      expect(run.isReadDue()).toBe(true);
      expect(run.given).toEqual([]);
    });

  test("a dropped page holds live copies back too, until its wait is over", () => {
    const run = new MailboxRun();
    run.reads([], 1);
    const [first, second] = [run.asks({ gaps: true }), run.asks({ gaps: true })];
    run.isAnswered(first, [], 1);
    run.isAnswered(second, [], 1, { retry_after_ms: 20_000 });
    run.now = 19_999;
    expect(run.hears(copy(2, "b"))).toBe("read");
    run.now = 20_000;
    run.reads([copy(2, "b")], 2);
    expect(run.hears(copy(3, "c"))).toBe("give");
  });

  test("RD13: a dropped page names one before any mailbox is known, and it holds the first read", () => {
    const run = new MailboxRun();
    const early = run.asks();
    run.recovers();
    run.isAnswered(early, [], 0, { retry_after_ms: 20_000 });
    run.now = 1000;
    expect(run.isReadDue()).toBe(false);
    run.now = 20_000;
    expect(run.isReadDue()).toBe(true);
  });

  test("a longer one that a page names after it counts", () => {
    const run = new MailboxRun();
    run.reads([], 1);
    run.beats(2);
    const [first, second] = [run.asks(), run.asks()];
    run.isAnswered(first, [], 1, { retry_after_ms: 1000 });
    run.isAnswered(second, [], 1, { retry_after_ms: 20_000 });
    run.now = 19_999;
    expect(run.isReadDue()).toBe(false);
    run.now = 20_000;
    expect(run.isReadDue()).toBe(true);
  });

  test("RD13: it stands where a heartbeat makes that mailbox the first known one", () => {
    const run = new MailboxRun();
    const early = run.asks();
    run.recovers();
    run.isAnswered(early, [], 0, { retry_after_ms: 20_000 });
    run.names("m1");
    run.now = 19_999;
    expect(run.isReadDue()).toBe(false);
    run.now = 20_000;
    expect(run.isReadDue()).toBe(true);
  });

  test("rule 11: it stands where a live copy makes that mailbox the present one", () => {
    const run = new MailboxRun();
    run.names("m1");
    const early = run.asks();
    run.recovers();
    run.isAnswered(early, [], 0, { mailbox_id: "m2", retry_after_ms: 20_000 });
    expect(run.hears(copy(1, "a"), "m2")).toBe("mailbox");
    run.now = 19_999;
    expect(run.isReadDue()).toBe(false);
    run.now = 20_000;
    expect(run.isReadDue()).toBe(true);
  });

  test("RD13: it ends with the first page that counts, where that one is of another mailbox", () => {
    const run = new MailboxRun();
    const early = run.asks();
    run.recovers();
    const read = run.asks();
    run.isAnswered(early, [], 0, { retry_after_ms: 24 * 60 * 60_000 });
    run.isAnswered(read, [copy(1, "a")], 1, { mailbox_id: "m2", more: true });
    expect(run.isReadDue()).toBe(true);
  });

  test("RD13: it ends at once where another mailbox turns out to be the first known one", () => {
    const run = new MailboxRun();
    const early = run.asks();
    run.recovers();
    run.isAnswered(early, [], 0, { retry_after_ms: 24 * 60 * 60_000 });
    run.names("m2");
    expect(run.isReadDue()).toBe(true);
  });
});

describe("RC6: what is finished stays finished when a copy comes to light below it", () => {
  test("the receipt names the last finished copy before the one that came to light, beside the gap", () => {
    const run = new MailboxRun();
    run.reads([copy(5, "a"), copy(7, "c")], 7);
    run.handles("a");
    run.isConfirmed(run.sends());
    run.handles("c");
    run.connects();
    run.reads([copy(6, "b"), copy(7, "c")], 7, { gaps: [gap] });
    run.saves(gap);
    expect(run.sends()).toMatchObject({ place: 5n, gaps: [gapIdOf(gap)] });
    run.handles("b");
    expect(run.sends()?.place).toBe(7n);
    expect(run.given).toEqual(["a", "c", "b"]);
  });
});

describe("rule 3: once the sign-in of a recovery is stored, one read goes at once", () => {
  test.each([
    ["over a full row", { isFree: false }],
    ["past a message that the host has put off", { hasWaiting: true }],
    ["before the pause of a not-now is over", { until: 5000 }],
  ] as const)("%s", (_what, held) => {
    const run = new MailboxRun();
    run.reads([copy(1, "a")], 1);
    expect(run.isReadDue(held)).toBe(false);
    run.recovers();
    expect(run.isReadDue({ ...held, listDue: true })).toBe(false);
    expect(run.isReadDue(held)).toBe(true);
    run.isAnswered(run.asks(held), [], 1);
    expect(run.isReadDue(held)).toBe(false);
  });
});

describe("rule 4: a message that only a dropped copy has shown holds the place until a page has gone over it", () => {
  for (const [what, copies, through] of [
    ["nothing", [], 1],
    ["a later copy alone", [copy(2, "b")], 2],
  ] as const)
    test(`a late first page shows it after another try showed ${what}`, () => {
      const run = new MailboxRun();
      const [first, second] = [run.asks(), run.asks()];
      run.isAnswered(second, copies, through);
      for (const { message_id } of copies) run.handles(message_id);
      run.isConfirmed(run.sends());
      run.isAnswered(first, [copy(1, "a")], 1);
      expect(run.sends()).toBeUndefined();
      expect(run.isReadDue()).toBe(true);
      const read = run.asks();
      expect(read.after).toEqual(new Map());
      run.isAnswered(read, [copy(1, "a"), ...copies], through);
      expect(run.given).toEqual([...copies.map(({ message_id }) => message_id), "a"]);
      expect(run.sends()).toBeUndefined();
      run.handles("a");
      expect(run.sends()?.place).toBe(BigInt(through));
    });

  test("the new page does not show it either, and the receipt goes once more", () => {
    const run = new MailboxRun();
    const [first, second] = [run.asks(), run.asks()];
    run.isAnswered(second, [], 1);
    run.isConfirmed(run.sends());
    run.isAnswered(first, [copy(1, "a")], 1);
    run.reads([], 1);
    expect(run.sends()?.place).toBe(1n);
    expect(run.isReadDue()).toBe(false);
  });

  test("one that was given up before the host got it holds the place no more once a page has gone over it", () => {
    const run = new MailboxRun();
    const [first, second] = [run.asks(), run.asks()];
    run.isAnswered(second, [copy(3, "a")], 3);
    run.isAnswered(first, [copy(1, "a")], 1);
    run.putsOff("a");
    run.reads([], 3);
    expect(run.isReadDue()).toBe(false);
    expect(run.sends()?.place).toBe(3n);
  });

  test("the page of a read that was given up lowers no place that a receipt has confirmed", () => {
    const run = new MailboxRun();
    const [first, second] = [run.asks(), run.asks()];
    run.isAnswered(second, [], 3);
    const receipt = run.sends();
    run.givesUp(first);
    run.isAnswered(first, [copy(1, "a")], 1);
    run.isConfirmed(receipt);
    expect(run.sends()).toBeUndefined();
    expect(run.isReadDue()).toBe(false);
  });

  test("the check of a receipt refuses a place above it", () => {
    const run = new MailboxRun();
    const [first, second] = [run.asks(), run.asks()];
    run.isAnswered(second, [], 1);
    expect(isSafe(run.state, [], new Map(), spot(1))).toBe(true);
    run.isAnswered(first, [copy(1, "a")], 1);
    expect(isSafe(run.state, [], new Map(), spot(1))).toBe(false);
  });

  test("a page whose read went out before the word does not answer it", () => {
    const run = new MailboxRun();
    run.reads([], 0);
    run.beats(1);
    const read = run.asks();
    expect(run.hears(copy(2, "b"))).toBe("read");
    run.isAnswered(read, [copy(1, "a"), copy(3, "c")], 3);
    run.handles("a");
    run.handles("c");
    expect(run.sends()?.place).toBe(1n);
    expect(run.isReadDue()).toBe(true);
    const again = run.asks();
    expect(again.after).toEqual(new Map());
    run.isAnswered(again, [], 3);
    expect(run.sends()?.place).toBe(3n);
  });

  test("a page whose read went out after the word answers it, though it goes on from the last number", () => {
    const run = new MailboxRun();
    run.reads([], 0);
    expect(run.hears(copy(2, "b"))).toBe("read");
    run.reads([copy(1, "a"), copy(3, "c")], 3);
    run.handles("a");
    run.handles("c");
    expect(run.sends()?.place).toBe(3n);
    expect(run.isReadDue()).toBe(false);
  });

  test("a mailbox that was left is shown by a late page, and comes back by another try that does not show it", () => {
    const run = new MailboxRun();
    run.reads([], 0);
    run.names("m2");
    run.reads([], 0, { mailbox_id: "m2" });
    run.names("m1");
    const [first, second] = [run.asks(), run.asks()];
    run.isAnswered(second, [], 0, { mailbox_id: "m2" });
    run.names("m1");
    const third = run.asks();
    expect(run.isAnswered(first, [copy(1, "a")], 1).kind).toBe("stale");
    expect(run.state.store).toBe("m2");
    run.isAnswered(third, [], 1);
    expect(run.state.store).toBe("m1");
    expect(run.sends()).toBeUndefined();
    run.reads([copy(1, "a")], 1);
    expect(run.given).toEqual(["a"]);
  });

  test("a word on a forgotten copy that both places have passed holds the place until one read from the start", () => {
    const run = new MailboxRun();
    run.reads([copy(1, "a")], 1);
    run.handles("a");
    run.isConfirmed(run.sends());
    run.now = 120_000;
    run.beats(2);
    run.reads([copy(2, "b")], 2);
    expect(run.hears(copy(1, "a"))).toBe("read");
    run.handles("b");
    expect(run.sends()).toBeUndefined();
    const read = run.asks();
    expect(read.after).toEqual(new Map());
    run.isAnswered(read, [copy(2, "b")], 2);
    expect(run.isReadDue()).toBe(false);
    expect(run.given).toEqual(["a", "b"]);
    expect(run.sends()?.place).toBe(2n);
  });

  test("a message heard of under two numbers holds the place at the lower one too", () => {
    const run = new MailboxRun();
    const read = run.asks();
    expect(run.hears(copy(1, "a"))).toBe("read");
    expect(run.hears(copy(2, "a"))).toBe("read");
    run.isAnswered(read, [], 1);
    expect(run.sends()).toBeUndefined();
    const again = run.asks();
    expect(again.after).toEqual(new Map());
    run.isAnswered(again, [copy(1, "a")], 2);
    expect(run.given).toEqual(["a"]);
  });

  test("a message that comes live under a higher number holds the lower one until the host has finished it", () => {
    const run = new MailboxRun();
    const read = run.asks();
    expect(run.hears(copy(1, "a"))).toBe("read");
    run.isAnswered(read, [], 1);
    expect(run.hears({ ...copy(2, "a"), before: 1n })).toBe("give");
    expect(run.sends()).toBeUndefined();
    expect(run.isReadDue()).toBe(false);
    run.handles("a");
    expect(run.sends()?.place).toBe(2n);
  });

  test("a page that goes over the number does not end its hold while the host has the message open", () => {
    const run = new MailboxRun();
    const first = run.asks();
    expect(run.hears(copy(1, "a"))).toBe("read");
    run.isAnswered(first, [], 1);
    const second = run.asks();
    expect(run.hears({ ...copy(2, "a"), before: 1n })).toBe("give");
    run.isAnswered(second, [], 2);
    expect(run.sends()).toBeUndefined();
    expect(run.isReadDue()).toBe(false);
    run.handles("a");
    expect(run.sends()?.place).toBe(2n);
  });

  test("a page that shows the message under a higher number alone does not end its hold while it is open", () => {
    const run = new MailboxRun();
    const first = run.asks();
    expect(run.hears(copy(1, "a"))).toBe("read");
    run.isAnswered(first, [], 1);
    const second = run.asks();
    expect(run.hears({ ...copy(2, "a"), before: 1n })).toBe("give");
    run.isAnswered(second, [copy(2, "a")], 2);
    expect(run.sends()).toBeUndefined();
    expect(run.isReadDue()).toBe(false);
    run.handles("a");
    expect(run.sends()?.place).toBe(2n);
  });

  test("no read goes for a number that has come live in the meantime", () => {
    const run = new MailboxRun();
    const read = run.asks();
    expect(run.hears(copy(1, "a"))).toBe("read");
    run.isAnswered(read, [], 0);
    expect(run.isReadDue()).toBe(true);
    expect(run.hears({ ...copy(1, "a"), before: 0n })).toBe("give");
    expect(run.isReadDue()).toBe(false);
  });

  test("a message that another mailbox gave to the host asks for no read of the one that stands again", () => {
    const run = new MailboxRun();
    run.reads([], 0);
    run.names("m2");
    const read = run.asks();
    run.names("m1");
    expect(run.hears(copy(1, "a"))).toBe("read");
    run.isAnswered(read, [copy(1, "a")], 1, { mailbox_id: "m2" });
    expect(run.given).toEqual(["a"]);
    run.names("m1");
    run.reads([], 1);
    expect(run.state.store).toBe("m1");
    expect(run.isReadDue()).toBe(false);
  });

  test("a page that goes on behind it does not go over it", () => {
    const run = new MailboxRun();
    const read = run.asks();
    expect(run.hears(copy(1, "a"))).toBe("read");
    run.isAnswered(read, [], 1);
    expect(run.hears({ ...copy(2, "a"), before: 1n })).toBe("give");
    run.beats(3);
    run.reads([copy(3, "c")], 3);
    expect(run.sends()).toBeUndefined();
    run.handles("a");
    expect(run.sends()?.place).toBe(2n);
  });

  test("the read that it owes names the highest such number, and leaves the mailbox out of `after`", () => {
    const run = new MailboxRun();
    const [first, second] = [run.asks(), run.asks()];
    run.isAnswered(second, [], 4);
    run.isAnswered(first, [copy(2, "a"), copy(3, "b")], 3);
    expect(run.asks()).toMatchObject({ mailbox_id: "m1", after: new Map(), reach: 3n });
  });

  test("it names no number that came while another mailbox was the present one", () => {
    const run = twoMailboxes();
    run.names("m1");
    const read = run.asks();
    run.hears(copy(1, "a"));
    run.isAnswered(read, [], 1);
    const { reach, ...rest } = run.asks();
    expect(reach).toBeUndefined();
    expect(rest).toMatchObject({ after: new Map() });
  });

  test("a page that went over its number without it brings a read from the place for its sake", () => {
    const run = new MailboxRun();
    const read = run.asks();
    expect(run.hears(copy(1, "a"))).toBe("read");
    run.isAnswered(read, [], 1);
    expect(run.asks()).toMatchObject({ why: "dropped", after: new Map() });
  });

  test("a page that ends below it does not go over it", () => {
    const run = new MailboxRun();
    run.reads([], 0);
    expect(run.hears(copy(2, "b"))).toBe("read");
    run.reads([copy(1, "a")], 1);
    run.handles("a");
    expect(run.sends()?.place).toBe(1n);
    expect(run.asks()).toMatchObject({ after: new Map([["s", 1n]]), reach: 2n });
  });

  test("a page of the mailbox that stands again does not go over it either, where it ends below it", () => {
    const run = new MailboxRun();
    run.reads([], 0);
    run.names("m2");
    run.reads([], 0, { mailbox_id: "m2" });
    expect(run.hears(copy(2, "b"))).toBe("read");
    run.reads([copy(1, "a")], 1);
    expect(run.hears({ ...copy(3, "c"), before: 1n })).toBe("give");
    run.handles("a");
    run.handles("c");
    expect(run.sends()?.place).toBe(1n);
    expect(run.asks()).toMatchObject({ why: "dropped", after: new Map() });
  });

  test("a page that shows it under a higher number answers it, though it came while the read was out", () => {
    const run = new MailboxRun();
    const read = run.asks();
    expect(run.hears(copy(1, "a"))).toBe("read");
    run.isAnswered(read, [copy(2, "b"), copy(3, "a")], 3);
    run.handles("b");
    expect(run.sends()?.place).toBe(2n);
  });

  test("two messages that had one number, the later one after a restore of the log, both hold it", () => {
    const run = new MailboxRun();
    const read = run.asks();
    for (const id of ["a", "b"]) expect(run.hears(copy(2, id))).toBe("read");
    run.isAnswered(read, [copy(1, "x"), copy(2, "b")], 2);
    for (const id of ["x", "b"]) run.handles(id);
    expect(run.sends()?.place).toBe(1n);
    expect(run.asks().after).toEqual(new Map());
  });

  test("a word on it in another mailbox leaves the one on this mailbox", () => {
    const run = new MailboxRun();
    run.reads([], 0);
    run.names("m2");
    run.reads([], 0, { mailbox_id: "m2" });
    for (const store of ["m1", "m2"]) expect(run.hears(copy(2, "a"), store)).toBe("read");
    run.names("m1");
    run.reads([], 0);
    expect(run.hears({ ...copy(3, "c"), before: 0n })).toBe("give");
    run.handles("c");
    expect(run.sends()?.place).toBe(0n);
    expect(run.asks().after).toEqual(new Map());
  });

  function twoMailboxes(): MailboxRun {
    const run = new MailboxRun();
    run.reads([], 0);
    run.names("m2");
    run.reads([copy(1, "x"), copy(2, "y")], 2, { mailbox_id: "m2" });
    for (const id of ["x", "y"]) run.handles(id);
    return run;
  }

  test("the place of the present mailbox says nothing about a word on one that was left", () => {
    const run = twoMailboxes();
    run.isConfirmed(run.sends());
    run.names("m1");
    const read = run.asks();
    run.hears(copy(1, "a"));
    run.isAnswered(read, [], 1);
    expect(run.state.store).toBe("m1");
    expect(run.sends()).toBeUndefined();
    expect(run.asks().after).toEqual(new Map());
  });

  test("a word on a mailbox that was left holds nothing in the present one, and no page of that one goes over it", () => {
    const run = twoMailboxes();
    run.hears(copy(1, "a"));
    run.reads([], 2, { mailbox_id: "m2" });
    expect(run.isReadDue()).toBe(false);
    expect(run.sends()?.place).toBe(2n);
    run.names("m1");
    run.reads([], 0);
    expect(run.hears({ ...copy(2, "b"), before: 0n })).toBe("give");
    run.handles("b");
    expect(run.sends()?.place).toBe(0n);
    expect(run.asks().after).toEqual(new Map());
  });
});
