import { describe, expect, test } from "bun:test";
import {
  A,
  B,
  bench,
  C,
  lost,
  noList,
  openLost,
  Program,
  SESSION,
  TRY_AGAIN,
} from "../../test/native/session-mail/bench";

describe("the list in force", () => {
  test("a list written back higher counts by that number after the records return to its first one", async () => {
    const { service, program } = bench();
    const { log } = service.moment();
    const { topics, ...base } = await program.signIn();
    const { records } = service.moment();
    service.restore({ log });
    service.growLog(1n);
    expect(await program.list({ start: false, base })).toEqual(TRY_AGAIN);
    expect((await program.known()).list_seq).toBe(2n);
    service.restore({ records }, { records: "records-2" });
    expect(service.list(SESSION)).toMatchObject({ list_seq: 2n, topics });
    expect((await program.known()).list_seq).toBe(2n);
    expect(service.moment().log.last).toBe(2n);
  });

  test("a list written back that the records do not know of has lost its gap with them", async () => {
    const { service, program } = bench();
    const { log } = service.moment();
    const base = await program.signIn();
    const { records } = service.moment();
    service.restore({ log });
    service.growLog(1n);
    await program.list({ start: false, base });
    expect(service.gaps(SESSION)).toEqual([openLost(0)]);
    service.restore({ records });
    expect(await program.known()).toMatchObject({ list_seq: 2n, gaps: true });
    expect(service.gaps(SESSION)).toEqual([openLost(0)]);
    expect(service.moment().log.last).toBe(2n);
  });

  test("while fan-out reads nothing, a newer list that the log holds no higher than an older one goes in again above both", async () => {
    const { service, program } = bench();
    const first = await program.signIn();
    const early = service.moment();
    service.holdFanout(true);
    service.growLog(2n);
    const { list: base } = await program.stored({ base: first, add: [B] });
    const { records } = service.moment();
    service.restore({ log: early.log, records: early.records });
    const second = await program.stored({ base: first, add: [C] });
    const third = await program.stored({ base: second.list });
    expect(third.list.list_seq).toBe(base.list_seq);
    service.restore({ records });
    expect(await program.list({ start: false, base })).toMatchObject({
      status: "changed",
      list: { list_seq: 4n, topics: [A, C] },
    });
    expect(service.gaps(SESSION)).toEqual([openLost(0)]);
  });

  test("while fan-out reads nothing, at the same running number the log's list counts over a copy under another identity of the records", async () => {
    const { service, program } = bench();
    const base = await program.signIn();
    const { log, records } = service.moment();
    service.holdFanout(true);
    await program.stored({ start: false, base, add: [B] });
    const { records: later } = service.moment();
    service.restore({ log, records });
    const { list } = await program.stored({ start: false, base, add: [C] });
    service.restore({ records: later }, { records: "records-2" });
    service.holdFanout(false);
    expect(await program.known()).toMatchObject({ list_seq: 2n, list_read: true, gaps: true });
    expect(service.list(SESSION)).toEqual(list);
  });

  test("a copy under another identity of the records counts where the log has no list", async () => {
    const { service, program } = bench();
    const { log } = service.moment();
    const { topics } = await program.signIn();
    const { records } = service.moment();
    service.restore({ log, records }, { log: "log-2", records: "records-2" });
    expect(await program.list()).toEqual(noList(1));
    expect(service.list(SESSION)).toMatchObject({ log_id: "log-2", list_seq: 1n, topics });
  });

  test("after older records came back only a base of null has to send the whole list", async () => {
    const { service, program } = bench();
    await program.signIn();
    const { log, records } = service.moment();
    service.restore({ log }, { log: "log-2" });
    await program.known();
    const listed = await program.list();
    if (!("list" in listed)) throw new Error("no recovered list");
    const { list: base } = await program.stored({ base: listed.list });
    service.restore({ records }, { records: "records-2" });
    expect(await program.list()).toEqual(noList(2));
    expect(await program.stored({ base })).toMatchObject({ list: { list_seq: 3n, topics: [A] } });
  });

  test("a gap noted before the first call hides no loss of both stores", async () => {
    const { service, program } = bench();
    const { records } = service.moment();
    await program.signIn();
    const { log } = service.moment();
    service.restore({ log, records }, { log: "log-2", records: "records-2" });
    service.noteGap(SESSION);
    expect(await program.list()).toEqual(noList(1));
  });
});

describe("the number below which no list is written", () => {
  test("a finished copy names it also where the log still has that entry at a lower number", async () => {
    const { service, program } = bench();
    const first = await program.signIn();
    const low = service.moment();
    const { list: base } = await program.stored({ start: false, base: first, add: [B] });
    const original = service.moment();
    service.restore({ log: low.log });
    service.growLog(2n);
    await program.list({ start: false, base });
    expect((await program.known()).list_seq).toBe(3n);
    service.restore({ log: original.log });
    expect(await program.known()).toMatchObject({ list_seq: 3n, list_read: true });
    service.topic(A, { refused: "no_right" });
    expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
    expect(service.moment().log.last).toBe(2n);
    service.growLog(3n);
    expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
    expect(service.list(SESSION)).toMatchObject({ list_seq: 4n, topics: [A, B] });
    expect((await program.known()).list_seq).toBe(5n);
    expect(service.list(SESSION)?.topics).toEqual([B]);
  });

  test("a base that met a short log names it also where the session's record had ended", async () => {
    const { service, program, pass } = bench();
    const { log_id } = await program.signIn();
    await pass(73 * 3_600_000);
    const base = { log_id, list_seq: 5n, write: "f".repeat(32) };
    expect(await program.list({ base })).toEqual(noList(null));
    expect(await program.list({ whole: true, base, add: [A] })).toEqual(TRY_AGAIN);
    service.growLog(5n);
    expect((await program.stored({ whole: true, base, add: [A] })).list.list_seq).toBe(6n);
  });

  test("the log's own last number makes a base plausible that is far above the session's lists", async () => {
    const { service, program } = bench();
    const first = await program.signIn();
    const { log, records } = service.moment();
    service.growLog(2_000_000n);
    const { list: base } = await program.stored({ base: first, add: [B] });
    service.restore({ log, records });
    service.growLog(base.list_seq);
    expect(await program.list({ base })).toEqual(noList(1));
  });

  test("a message that fan-out has copied holds every list above its number in the log", async () => {
    const { service, program, store } = bench();
    const base = await program.signIn();
    const { log, records } = service.moment();
    store(1);
    service.restore({ log, records });
    const change = { start: false, base, add: [B] };
    expect(await program.list(change)).toEqual(TRY_AGAIN);
    expect(service.moment().log.last).toBe(1n);
    service.growLog(2n);
    expect((await program.stored(change)).list.list_seq).toBe(3n);
  });
});

describe("what is owed", () => {
  test.each(["add", "remove"] as const)(
    "a topic in taken_off stays on each list that rests on a base, and ends with `%s`",
    async (touch) => {
      const { service, clock, program } = bench();
      const first = await program.signIn([B]);
      await new Program(service, clock, "program-2").stored({ base: first, add: [A] });
      service.topic(A, { refused: "no_right" });
      await program.known();
      const base = service.list(SESSION);
      const { list } = await program.stored({ base, add: [C] });
      expect(list.taken_off).toEqual(new Map([["no_right", [A]]]));
      const touched = await program.stored({ start: false, base: list, [touch]: [A] });
      expect(touched.list.taken_off).toEqual(new Map());
    }
  );

  test("a whole list takes no old taken_off over, and refuses a closed topic that it names", async () => {
    const { service, program } = bench();
    await program.signIn([A, B]);
    service.topic(A, { refused: "no_right" });
    service.topic(C, { refused: "private_project" });
    const { list_seq, list_write } = await program.known();
    expect(service.list(SESSION)?.taken_off).toEqual(new Map([["no_right", [A]]]));
    await program.end(service.list(SESSION)?.list_id ?? "");
    const base = { log_id: "log-1", list_seq: list_seq ?? 0n, write: list_write ?? "" };
    await program.list({ base });
    const { list, refused } = await program.stored({ whole: true, base, add: [B, C] });
    expect(list.topics).toEqual([B]);
    expect(list.taken_off).toEqual(new Map());
    expect(refused).toEqual([{ topic: C, reason: "private_project" }]);
  });

  test("a number lost while nobody knew one is a gap of its own once the restore's gap is confirmed", async () => {
    const { service, program } = bench();
    await program.signIn();
    const { log, records } = service.moment();
    service.restore({ log, records }, { log: "log-2", records: "records-2" });
    await program.receipt({ log_id: "log-2", gaps: (await program.page()).gaps });
    expect(service.gaps(SESSION)).toEqual([]);
    const early = service.moment();
    await program.list();
    const { list: base } = await program.stored({ whole: true, add: [A, B] });
    service.restore({ log: early.log, records: early.records });
    service.growLog(2n);
    expect(await program.list({ base })).toEqual(noList(1));
    expect(service.gaps(SESSION)).toEqual([openLost(0)]);
  });

  test.each([
    { add: [A], more: 0 },
    { add: [A, B], more: 1 },
  ])(
    "a whole list of $add.length topics leaves $more of the older one's waiting topics owed, and counts it from its own time",
    async ({ add, more }) => {
      const { service, program, pass } = bench();
      service.topic(B, { later: 30_000 });
      await program.list();
      await program.stored({ whole: true, add: [A, B] });
      await pass(1_000);
      const { log, records } = service.moment();
      service.restore({ log, records }, { log: "log-2", records: "records-2" });
      await program.list();
      const { list: base } = await program.stored({ whole: true, add });
      const before = service.gaps(SESSION);
      service.topic(B);
      await program.stored({ start: false, base, add: [B] });
      expect(service.gaps(SESSION)).toEqual(
        [...before, lost(1_000)].slice(0, before.length + more)
      );
    }
  );

  test("a log with a new identity keeps the wish for a whole list, and a number lost there comes beside it", async () => {
    const { service, program } = bench();
    await program.signIn();
    service.growLog(2n);
    const none = noList(1);
    expect(
      await program.list({ base: { log_id: "log-1", list_seq: 2n, write: "f".repeat(32) } })
    ).toEqual(none);
    const first = service.gaps(SESSION)[0];
    expect(first).toEqual(openLost(0));
    service.restore({ log: service.moment().log }, { log: "log-2" });
    expect(await program.list()).toEqual(none);
    const recovered = service.gaps(SESSION)[1];
    expect(service.gaps(SESSION)).toEqual([first, lost(0)]);
    service.growLog(3n);
    expect(
      await program.list({ base: { log_id: "log-2", list_seq: 3n, write: "e".repeat(32) } })
    ).toEqual(none);
    expect(service.gaps(SESSION)).toEqual([openLost(0), openLost(0)]);
    expect(service.gaps(SESSION)[0]).toEqual(first);
    expect(service.gaps(SESSION)[1]?.gap_id).not.toBe(recovered?.gap_id);
    expect(await program.list()).toEqual(none);
    service.growLog(4n);
    expect(
      await program.list({ base: { log_id: "log-2", list_seq: 4n, write: "d".repeat(32) } })
    ).toEqual(none);
    expect(service.gaps(SESSION)).toEqual([openLost(0), openLost(0)]);
    await program.stored({ whole: true, add: [B] });
    expect(await program.list()).toMatchObject({ status: "changed", list: { topics: [B] } });
  });
});
