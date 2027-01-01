import { describe, expect, test } from "bun:test";
import { A, B, bench, HOUR, lost, openLost, SESSION } from "../../test/native/session-mail/bench";

describe("when a loss of a store or of a copy began", () => {
  test("a mailbox restore whose before matches the record starts at the through entry's time", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    await pass(5_000);
    store(1);
    const { mailboxes } = service.moment();
    await pass(4_000);
    store(2);
    service.restore({ mailboxes }, { mailboxes: "mailbox-2" }, 1n);
    await pass(3_000);
    expect((await program.page()).gaps).toEqual([lost(5_000, undefined, "mailbox-2")]);
  });

  test("a mailbox restore with through 0 starts 72 hours before the newest message that a lost copy named", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    const { mailboxes } = service.moment();
    await pass(5_000);
    store(1);
    await pass(4_000);
    service.restore({ mailboxes }, { mailboxes: "mailbox-2" });
    await pass(3_000);
    expect((await program.page()).gaps).toEqual([lost(5_000 - 72 * HOUR, undefined, "mailbox-2")]);
  });

  test("a log restore with through 0 starts 72 hours before the last entry that fan-out had read", async () => {
    const { service, program, pass } = bench();
    const { log } = service.moment();
    await pass(5_000);
    await program.signIn();
    await pass(4_000);
    service.restore({ log }, { log: "log-2" });
    await pass(3_000);
    expect((await program.page()).gaps).toEqual([lost(5_000 - 72 * HOUR)]);
  });

  test("a mailbox restore with through 0 starts 144 hours before it where fan-out never named a message", async () => {
    const { service, program, pass } = bench();
    await program.signIn();
    const { mailboxes } = service.moment();
    await pass(5_000);
    service.restore({ mailboxes }, { mailboxes: "mailbox-2" });
    await pass(3_000);
    expect((await program.page()).gaps).toEqual([lost(5_000 - 144 * HOUR, undefined, "mailbox-2")]);
  });

  test("a bucket of fan-out that is lost with the mailboxes holds no time for them", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    const { mailboxes } = service.moment();
    store(1);
    const { fanout } = service.moment();
    await pass(5_000);
    service.restore({ mailboxes, fanout }, { mailboxes: "mailbox-2", fanout: "fanout-2" });
    await pass(3_000);
    expect((await program.page()).gaps).toEqual([
      openLost(5_000 - 72 * HOUR, undefined, "mailbox-2"),
    ]);
  });

  test("a store and a copy that are lost at once are one gap, which names the copy", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    store(1);
    await pass(5_000);
    store(2);
    const { mailboxes } = service.moment();
    await pass(4_000);
    service.restore({ mailboxes }, { mailboxes: "mailbox-2" }, 2n);
    service.loseCopy(SESSION, 1n);
    await pass(3_000);
    expect((await program.page()).gaps).toEqual([openLost(12_000, 1, "mailbox-2")]);
  });

  test("a log restore whose before matches the record starts at the restored log's newest entry", async () => {
    const { service, program, pass } = bench();
    await pass(5_000);
    const first = await program.signIn([A, B]);
    const { log } = service.moment();
    await pass(4_000);
    await program.stored({ start: false, base: first, remove: [A] });
    service.restore({ log }, { log: "log-2" });
    await pass(3_000);
    expect((await program.page()).gaps).toEqual([lost(5_000)]);
  });

  test("a lost copy starts when the newest copy before it was stored that a later one names", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    await pass(5_000);
    store(1);
    await pass(4_000);
    store(2);
    await pass(1_000);
    store(3);
    store(4);
    service.loseCopy(SESSION, 3n);
    await pass(3_000);
    expect((await program.page()).gaps).toEqual([lost(5_000, 3)]);
  });

  test("a lost copy right behind the first one starts 72 hours before the gap with open_start", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    store(1);
    await pass(4_000);
    store(2);
    store(3);
    service.loseCopy(SESSION, 2n);
    await pass(3_000);
    expect((await program.page()).gaps).toEqual([openLost(7_000, 2)]);
  });

  test("a gap of fan-out counts as a copy before the lost one, where a later copy names it", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    await pass(5_000);
    service.storeGap(SESSION);
    const known = (await program.page()).gaps;
    await program.receipt({ gaps: known });
    await pass(4_000);
    store(1);
    store(2);
    service.loseCopy(SESSION, 3n);
    await pass(3_000);
    expect((await program.page()).gaps).toEqual([lost(5_000, 3)]);
  });

  test("a lost copy without a standing copy before it starts 72 hours before the gap with open_start", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    await pass(5_000);
    store(1);
    service.loseCopy(SESSION, 1n);
    await pass(3_000);
    expect((await program.page()).gaps).toEqual([openLost(8_000, 1)]);
  });
});
