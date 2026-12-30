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

  test("words that come while no read is out bring one read together", () => {
    const run = leaves("m1", "m2");
    for (const seq of [1, 2, 3]) run.hears(copy(seq), "m1");
    run.reads([], 0, { mailbox_id: "m2" });
    expect(run.isReadDue()).toBe(false);
  });
});
