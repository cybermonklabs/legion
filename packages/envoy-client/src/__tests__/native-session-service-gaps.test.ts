import { describe, expect, test } from "bun:test";
import { encodeSessionReceiptRequest } from "@legion/contracts/envoy-native";
import {
  A,
  B,
  bench,
  HOUR,
  lost,
  noList,
  openLost,
  SESSION,
  START,
} from "../../test/native/session-mail/bench";

describe("lost gap times and open_start", () => {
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

  test("a fan-out gap keeps its stored time and can cover mail from before it", async () => {
    const { service, program, pass } = bench();
    await program.signIn();
    await pass(5_000);
    service.storeGap(SESSION);
    await pass(3_000);
    expect((await program.page()).gaps).toEqual([{ ...lost(5_000), open_start: true }]);
  });

  test("a topic held in waiting starts at the whole list's time without open_start", async () => {
    const { service, program, pass } = bench();
    service.topic(B, { later: 30_000 });
    await pass(5_000);
    await program.list();
    const { list: base } = await program.stored({ whole: true, add: [A, B] });
    const first = (await program.page()).gaps;
    expect(first).toEqual([openLost(5_000)]);
    await program.receipt({ gaps: first });
    await pass(30_000);
    service.topic(B);
    await program.stored({ start: false, base, add: [B] });
    expect((await program.page()).gaps).toEqual([lost(5_000)]);
  });

  test("mail that ends unread after 72 hours starts 72 hours before the gap with open_start", async () => {
    const { program, store, pass } = bench();
    await program.signIn();
    await pass(5_000);
    store(1);
    await pass(40 * HOUR);
    await program.beat();
    await pass(33 * HOUR);
    expect((await program.page()).gaps).toEqual([openLost(73 * HOUR + 5_000, 1)]);
  });

  test("a list lost under the same log starts 72 hours before the gap with open_start", async () => {
    const { service, program, pass } = bench();
    const first = await program.signIn();
    const { log } = service.moment();
    await pass(5_000);
    const { list: base } = await program.stored({ start: false, base: first, add: [B] });
    service.restore({ log });
    service.growLog(2n);
    await pass(3_000);
    expect((await program.page()).gaps).toEqual([]);
    await program.list({ start: false, base });
    expect((await program.page()).gaps).toEqual([openLost(8_000)]);
  });

  test("a list and a copy that are lost at once are one gap, which names the copy", async () => {
    const { service, program, store, pass } = bench();
    const first = await program.signIn();
    store(1);
    const { log } = service.moment();
    await pass(5_000);
    await program.stored({ start: false, base: first, add: [B] });
    service.restore({ log });
    service.growLog(3n);
    service.loseCopy(SESSION, 1n);
    await pass(3_000);
    expect((await program.page()).gaps).toEqual([openLost(8_000, 1)]);
  });

  test("a list and the mailboxes that are lost at once are one gap, whose start nobody knows", async () => {
    const { service, program, store, pass } = bench();
    const first = await program.signIn();
    const { log, records } = service.moment();
    await pass(5_000);
    store(1);
    await program.stored({ start: false, base: first, add: [B] });
    const { mailboxes } = service.moment();
    service.restore({ log, records, mailboxes }, { mailboxes: "mailbox-2" }, 1n);
    await pass(3_000);
    expect((await program.page()).gaps).toEqual([openLost(8_000, undefined, "mailbox-2")]);
  });

  test("a base lost in both stores under the same log starts 72 hours before the gap with open_start", async () => {
    const { service, program, pass } = bench();
    await program.signIn();
    service.growLog(2n);
    await pass(8_000);
    expect(
      await program.list({ base: { log_id: "log-1", list_seq: 2n, write: "f".repeat(32) } })
    ).toEqual(noList(1));
    expect(service.gaps(SESSION)).toEqual([openLost(8_000)]);
  });

  test("an implausible start base starts 72 hours before the gap with open_start", async () => {
    const { service, program, pass } = bench();
    await program.signIn();
    await pass(8_000);
    await program.list({ base: { log_id: "log-1", list_seq: 1_000_002n, write: "f".repeat(32) } });
    expect(service.gaps(SESSION)).toEqual([openLost(8_000)]);
  });

  test("no list after a long absence starts 72 hours before the gap with open_start", async () => {
    const { program, pass } = bench();
    const first = await program.signIn();
    await pass(73 * HOUR);
    await program.list({ base: first });
    await program.stored({ whole: true, base: first, add: [A] });
    expect((await program.page()).gaps).toEqual([openLost(73 * HOUR)]);
  });

  test("two mailbox restores that the session slept through start 72 hours before the gap with open_start", async () => {
    const { service, program, store, pass } = bench();
    await program.signIn();
    store(1);
    const { mailboxes } = service.moment();
    await pass(5_000);
    service.restore({ mailboxes }, { mailboxes: "mailbox-2" }, 1n);
    await pass(2_000);
    service.restore({ mailboxes }, { mailboxes: "mailbox-3" }, 1n);
    await pass(3_000);
    expect((await program.page()).gaps).toEqual([openLost(10_000, undefined, "mailbox-3")]);
  });

  test("two log restores that the session slept through start 72 hours before the gap with open_start", async () => {
    const { service, program, pass } = bench();
    await program.signIn();
    const { log } = service.moment();
    await pass(5_000);
    service.restore({ log }, { log: "log-2" });
    await pass(2_000);
    service.restore({ log }, { log: "log-3" });
    await pass(3_000);
    expect((await program.page()).gaps).toEqual([openLost(10_000)]);
  });

  test("a new store of the records starts 72 hours before the gap with open_start", async () => {
    const { service, program, pass } = bench();
    await program.signIn();
    const { records } = service.moment();
    await pass(5_000);
    service.restore({ records }, { records: "records-2" });
    await pass(3_000);
    expect((await program.page()).gaps).toEqual([openLost(8_000)]);
  });

  test("a receipt confirms an open_start gap by its name alone, and joined gaps keep last_lost and open_start", async () => {
    const { service, program, pass } = bench();
    await program.signIn();
    await pass(5_000);
    const { records } = service.moment();
    service.restore({ records }, { records: "records-2" });
    const [openGap] = (await program.page()).gaps;
    expect(openGap).toEqual(openLost(5_000));
    if (openGap === undefined) throw new Error("no open gap");
    const receipt = JSON.parse(
      encodeSessionReceiptRequest({
        request_id: program.id(),
        mailbox_id: "mailbox-1",
        log_id: "log-1",
        places: new Map(),
        handled: null,
        gaps: [openGap],
        given_again: [],
      })
    );
    expect(receipt.gaps).toEqual([{ session: SESSION, gap_id: openGap.gap_id }]);
    await program.receipt({ gaps: [openGap] });
    expect((await program.page()).gaps).toEqual([]);

    for (let n = 1; n <= 31; n += 1) service.noteGap(SESSION, { last_lost: BigInt(n) });
    service.noteGap(SESSION, { since: START + 10_000, last_lost: 32n });
    service.noteGap(SESSION, { since: START + 10_005, open_start: true });
    expect(service.gaps(SESSION).at(-1)).toEqual({
      gap_id: expect.stringMatching(/^[0-9a-f]{32}$/),
      kind: "lost",
      session: SESSION,
      mailbox_id: "mailbox-1",
      since: START + 10_000,
      last_lost: 32n,
      open_start: true,
    });
  });
});
