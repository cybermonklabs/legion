import { describe, expect, test } from "bun:test";
import {
  A,
  B,
  bench,
  HOUR,
  listAt,
  lost,
  openLost,
  Program,
  SESSION,
} from "../../test/native/session-mail/bench";

describe("the list of a base in the log", () => {
  test("an older list that stands there was not lost, and one before the log's first number is not told", async () => {
    const { service, program, pass } = bench();
    const first = await program.signIn();
    await pass(40 * HOUR);
    const { list: base } = await program.stored({ start: false, base: first, add: [B] });
    const standing = await program.list({ start: false, base: first });
    expect(standing).toMatchObject({ status: "changed", list: base });
    expect(standing).not.toHaveProperty("gap");
    await pass(40 * HOUR);
    await program.beat();
    const ended = await program.list({ start: false, base: listAt(1, 0) });
    expect(ended).toMatchObject({ status: "changed" });
    expect(ended).not.toHaveProperty("gap");
    expect(service.gaps(SESSION)).toEqual([]);
    const { list } = await program.stored({ start: false, base });
    expect(list.list_seq).toBe(3n);
  });

  test("the list in force counts by number and id also once its first writing has left the log", async () => {
    const { service, program, pass } = bench();
    const base = await program.signIn();
    for (const _ of [1, 2]) {
      await pass(40 * HOUR);
      await program.beat();
    }
    const stored = await program.stored({ start: false, base });
    expect(stored).not.toHaveProperty("gap");
    expect(service.gaps(SESSION)).toEqual([]);
  });

  test("a list lost with the end of the log under the identity just before starts at that end", async () => {
    const { service, program, store, pass } = bench();
    const first = await program.signIn();
    await pass(5_000);
    store(1);
    const { log } = service.moment();
    await pass(5_000);
    const { list: second } = await program.stored({ start: false, base: first, add: [B] });
    const { list: base } = await program.stored({ start: false, base: second, remove: [B] });
    service.restore({ log }, { log: "log-2" });
    await pass(3_000);
    expect(await program.list({ start: false, base })).toMatchObject({
      status: "changed",
      list: { log_id: "log-2", list_seq: 3n, write: base.write },
      gap: lost(5_000),
    });
    expect(service.gaps(SESSION)).toEqual([lost(5_000)]);
  });

  test("a list that goes back to its own number in the same call was not lost", async () => {
    const { service, program } = bench();
    const first = await program.signIn();
    const { log } = service.moment();
    const { list: base } = await program.stored({ start: false, base: first, add: [B] });
    const older = service.noteGap(SESSION);
    service.restore({ log }, { log: "log-2" });
    const stored = await program.stored({ start: false, base });
    expect(stored.list).toMatchObject({ log_id: "log-2", list_seq: 3n, topics: [A, B] });
    expect(stored).not.toHaveProperty("gap");
    expect(service.gaps(SESSION)).toEqual([older, lost(0)]);
  });

  test("an older identity counts by the id of a list that stands, and any other list of it is lost", async () => {
    const { service, program, pass } = bench();
    const base = await program.signIn();
    const { log } = service.moment();
    await pass(5_000);
    service.restore({ log }, { log: "log-2" });
    await program.known();
    service.restore({ log }, { log: "log-3" });
    await program.receipt({ log_id: "log-3", gaps: (await program.page()).gaps });
    const other = await program.list({ start: false, base: listAt(1, 0) });
    expect(other).toMatchObject({ status: "changed", gap: openLost(5_000) });
    const { list } = await program.stored({ start: false, base });
    expect(list).toMatchObject({ log_id: "log-3", list_seq: 2n });
  });

  test("a number that the restored log has kept is no proof of a list under another id", async () => {
    const { service, program } = bench();
    await program.signIn();
    service.restore({ log: service.moment().log }, { log: "log-2" });
    expect(await program.list({ start: false, base: listAt(1, 0) })).toMatchObject({
      status: "changed",
      gap: openLost(0),
    });
  });
});

describe("the gap in the answer to a list", () => {
  test("it is the one of this base alone, so the next number brings none", async () => {
    const { service, program } = bench();
    const { list_seq } = await program.signIn();
    const changed = await program.list({ start: false, base: listAt(Number(list_seq), 0) });
    if (!("status" in changed) || changed.status !== "changed") throw new Error("not changed");
    expect(service.gaps(SESSION)).toEqual([openLost(0)]);
    expect(changed.gap).toEqual(service.gaps(SESSION)[0]);
    expect(await program.stored({ start: false, base: changed.list })).not.toHaveProperty("gap");
    expect(service.gaps(SESSION)).toHaveLength(1);
  });

  test("a gap that is not for the base stands in the record alone", async () => {
    const { service, program } = bench();
    service.topic(B, { later: 30_000 });
    await program.list();
    const resumed = await program.stored({ whole: true, add: [A, B] });
    expect(resumed).not.toHaveProperty("gap");
    service.topic(B);
    const waited = await program.stored({ start: false, base: resumed.list, add: [B] });
    expect(waited).not.toHaveProperty("gap");
    expect(service.gaps(SESSION)).toEqual([openLost(0), lost(0)]);
  });

  test("a list of any program that ends the wish for a whole one brings what passed since then", async () => {
    const { service, clock, program, pass } = bench();
    const first = await program.signIn();
    const { log, records } = service.moment();
    const { list: base } = await program.stored({ start: false, base: first, add: [B] });
    service.restore({ log, records });
    service.growLog(2n);
    expect(await program.list({ base })).toEqual({ status: "no_list" });
    await program.receipt({ gaps: service.gaps(SESSION) });
    await pass(500);
    const other = new Program(service, clock, "program-2");
    const stored = await other.stored({ base: first });
    expect(service.gaps(SESSION)).toEqual([lost(0)]);
    expect(stored.gap).toEqual(service.gaps(SESSION)[0]);
  });

  test("one call that finds a base lost and takes a topic that had to wait notes one gap", async () => {
    const { service, program, pass } = bench();
    service.topic(B, { later: 30_000 });
    await program.list();
    await program.stored({ whole: true, add: [A, B] });
    await program.receipt({ gaps: service.gaps(SESSION) });
    service.growLog(2n);
    await pass(1_000);
    service.topic(B);
    const base = listAt(2, 0);
    const { gap } = await program.stored({ whole: true, base, add: [A, B] });
    expect(service.gaps(SESSION)).toEqual([openLost(1_000)]);
    expect(gap).toEqual(service.gaps(SESSION)[0]);
  });
});
