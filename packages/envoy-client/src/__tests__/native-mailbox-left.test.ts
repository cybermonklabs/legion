import { describe, expect, test } from "bun:test";
import { copy, MailboxRun } from "../../test/native/mailbox-bench";

describe("rule 2: each word about a mailbox that was left asks for a read that goes out after it", () => {
  function leaves(...stores: readonly string[]): MailboxRun {
    const run = new MailboxRun();
    for (const store of stores) {
      run.names(store);
      run.reads([], 0, { mailbox_id: store });
    }
    return run;
  }

  test("a second word that comes while the read is out brings one more read", () => {
    const run = leaves("m1", "m2");
    expect(run.hears(copy(1, "a"), "m1")).toBe("read");
    const read = run.asks();
    run.hears(copy(2, "b"), "m1");
    run.isAnswered(read, [], 0, { mailbox_id: "m2" });
    expect(run.isReadDue()).toBe(true);
    run.reads([], 0, { mailbox_id: "m2" });
    expect(run.isReadDue()).toBe(false);
  });

  test("that read names no number and no reach, though the present mailbox has both", () => {
    const run = leaves("m1", "m2");
    run.hears(copy(1, "a"), "m1");
    const read = run.asks();
    run.hears(copy(4, "d"), "m2");
    run.hears(copy(2, "b"), "m1");
    run.isAnswered(read, [copy(1, "x")], 1, { mailbox_id: "m2", more: true });
    const next = run.asks();
    expect(next.after.size).toBe(0);
    expect(next.reach).toBeUndefined();
    expect(next.mailbox_id).toBeUndefined();
  });

  test("the second word may name another mailbox that was left", () => {
    const run = leaves("m1", "m2", "m3");
    run.hears(copy(1, "a"), "m2");
    const read = run.asks();
    run.hears(copy(1, "b"), "m1");
    run.isAnswered(read, [], 0, { mailbox_id: "m3" });
    expect(run.isReadDue()).toBe(true);
    run.reads([], 0, { mailbox_id: "m3" });
    expect(run.isReadDue()).toBe(false);
  });

  test("mail of a mailbox that is back waits for no heartbeat", () => {
    const run = leaves("m1", "m2");
    run.hears(copy(1, "late"), "m1");
    const read = run.asks();
    run.hears(copy(2, "new"), "m1");
    run.isAnswered(read, [], 0, { mailbox_id: "m2" });
    expect(run.isReadDue()).toBe(true);
    run.reads([copy(2, "new")], 2);
    expect(run.given).toEqual(["new"]);
    expect(run.state.store).toBe("m1");
  });

  test("a dropped page of a third mailbox does not take the place of the word before it", () => {
    const run = leaves("m1");
    run.connects();
    const early = run.asks();
    run.names("m2");
    const read = run.asks();
    run.hears(copy(1, "a"), "m1");
    expect(run.isAnswered(early, [], 0, { mailbox_id: "m3" }).kind).toBe("stale");
    expect(run.isAnswered(read, [], 0, { mailbox_id: "m3" }).kind).toBe("page");
    expect(run.isReadDue()).toBe(true);
    run.reads([], 0, { mailbox_id: "m3" });
    expect(run.isReadDue()).toBe(false);
  });

  test("the move to that third mailbox answers no word about another one", () => {
    const run = leaves("m1");
    run.connects();
    const early = run.asks();
    run.names("m2");
    run.hears(copy(1, "a"), "m1");
    run.isAnswered(early, [], 0, { mailbox_id: "m3" });
    run.beats(1, "m3");
    expect(run.state.store).toBe("m3");
    const next = run.asks();
    expect(next.after.size).toBe(0);
    expect(next.reach).toBeUndefined();
    expect(next.mailbox_id).toBeUndefined();
  });

  test("words that come while no read is out bring one read together", () => {
    const run = leaves("m1", "m2");
    for (const seq of [1, 2, 3]) run.hears(copy(seq), "m1");
    run.reads([], 0, { mailbox_id: "m2" });
    expect(run.isReadDue()).toBe(false);
  });

  test("a copy of it that comes while its page is on the way brings one more read, which names no number", () => {
    const run = leaves("m1", "m2");
    run.names("m1");
    const read = run.asks();
    expect(run.hears(copy(1, "a"), "m1")).toBe("read");
    run.isAnswered(read, [], 0);
    expect(run.state.store).toBe("m1");
    expect(run.isReadDue()).toBe(true);
    expect(run.isReadDue({ isFree: false })).toBe(false);
    const lost = run.asks();
    run.givesUp(lost);
    expect(run.isReadDue()).toBe(true);
    const next = run.asks();
    expect([next.after.get("s"), next.reach]).toEqual([0n, undefined]);
    run.isAnswered(next, [], 0);
    expect(run.isReadDue()).toBe(false);
  });

  test("a live copy that is the next one is given while that one more read is owed", () => {
    const run = leaves("m1", "m2");
    run.names("m1");
    const read = run.asks();
    run.hears(copy(2, "b"), "m1");
    run.isAnswered(read, [], 0);
    expect(run.isReadDue()).toBe(true);
    expect(run.hears(copy(1, "a"), "m1")).toBe("give");
    expect(run.isReadDue()).toBe(true);
  });

  test("a second copy of an open message that comes while a read is out brings no more read", () => {
    const run = new MailboxRun();
    run.reads([copy(1, "a")], 1);
    const read = run.asks({ gaps: true });
    expect(run.hears(copy(1, "a"))).toBe("read");
    run.isAnswered(read, [], 1);
    expect(run.isReadDue()).toBe(false);
  });

  test("a second copy of an open message brings no read for an older number above it", () => {
    const run = leaves("m1", "m2");
    run.hears(copy(5, "e"), "m1");
    run.reads([], 0);
    expect(run.hears(copy(1, "a"), "m1")).toBe("give");
    const read = run.asks({ gaps: true });
    expect(run.hears(copy(1, "a"), "m1")).toBe("read");
    run.isAnswered(read, [], 1);
    expect(run.isReadDue()).toBe(false);
  });

  test("a dropped copy of the mailbox that a page leaves brings no read for an older number of the next one", () => {
    const run = leaves("m1", "m2");
    run.hears(copy(5, "e"), "m1");
    const read = run.asks();
    run.hears(copy(1, "x"), "m2");
    run.isAnswered(read, [], 0);
    expect(run.state.store).toBe("m1");
    expect(run.isReadDue()).toBe(false);
  });

  test("a dropped copy of the mailbox that a page leaves brings no read of the next one", () => {
    const run = leaves("m1", "m2");
    run.hears(copy(1, "a"), "m1");
    const read = run.asks();
    expect(run.hears(copy(5, "e"), "m2")).toBe("read");
    run.isAnswered(read, [], 0, { mailbox_id: "m3" });
    expect(run.state.store).toBe("m3");
    expect(run.isReadDue()).toBe(false);
  });
});
