import { describe, expect, test } from "bun:test";
import {
  A,
  B,
  bench,
  lost,
  Program,
  SESSION,
  TRY_AGAIN,
} from "../../test/native/session-mail/bench";

describe("the list in force", () => {
  test("a list written back higher counts by that number after the records return to its first one", async () => {
    const { service, program } = bench();
    const { log } = service.moment();
    const { topics } = await program.signIn();
    const { records } = service.moment();
    service.restore({ log });
    service.growLog(1n);
    expect((await program.known()).list_seq).toBe(2n);
    service.restore({ records }, { records: "records-2" });
    expect(service.list(SESSION)).toMatchObject({ list_seq: 2n, topics });
    expect((await program.known()).list_seq).toBe(2n);
    expect(service.moment().log.last).toBe(2n);
  });

  test("a gap noted before the first call hides no loss of both stores", async () => {
    const { service, program } = bench();
    const { records } = service.moment();
    await program.signIn();
    const { log } = service.moment();
    service.restore({ log, records }, { log: "log-2", records: "records-2" });
    service.noteGap(SESSION);
    expect(await program.list()).toEqual({ status: "no_list" });
  });
});

describe("the number below which no list is written", () => {
  test("a finished copy names it also where the log still has that entry at a lower number", async () => {
    const { service, program } = bench();
    const first = await program.signIn();
    const low = service.moment();
    await program.stored({ start: false, base: first, add: [B] });
    const original = service.moment();
    service.restore({ log: low.log });
    service.growLog(2n);
    expect((await program.known()).list_seq).toBe(3n);
    service.restore({ log: original.log });
    service.topic(A, { refused: "no_right" });
    expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
    expect(service.moment().log.last).toBe(2n);
    service.growLog(3n);
    expect((await program.known()).list_seq).toBe(5n);
    expect(service.list(SESSION)?.topics).toEqual([B]);
  });

  test("a base that met a short log names it also where the session's record had ended", async () => {
    const { program, pass } = bench();
    const { log_id } = await program.signIn();
    await pass(73 * 3_600_000);
    expect(await program.list({ base: { log_id, list_seq: 5n } })).toEqual(TRY_AGAIN);
    expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
  });

  test("a base that only a caller named does not make a far higher one plausible", async () => {
    const { service, program } = bench();
    const { log_id } = await program.signIn();
    const named = { log_id, list_seq: 600_000n };
    expect(await program.list({ start: false, base: named })).toEqual(TRY_AGAIN);
    service.growLog(600_000n);
    const base = { log_id, list_seq: 1_200_000n };
    expect(await program.list({ start: false, base })).toMatchObject({ status: "changed" });
  });
});

describe("what is owed", () => {
  test.each(["add", "remove"] as const)(
    "a topic in taken_off outlives a whole list and ends with `%s`",
    async (touch) => {
      const { service, clock, program } = bench();
      const first = await program.signIn([B]);
      await new Program(service, clock, "program-2").stored({ base: first, add: [A] });
      service.topic(A, { refused: "no_right" });
      await program.known();
      const { log, records } = service.moment();
      service.restore({ log, records }, { log: "log-2", records: "records-2" });
      const { list } = await program.stored({ whole: true, add: [B] });
      expect(list.taken_off).toEqual(new Map([["no_right", [A]]]));
      const touched = await program.stored({ start: false, base: list, [touch]: [A] });
      expect(touched.list.taken_off).toEqual(new Map());
    }
  );

  test("a log with a new identity keeps the wish for a whole list, and a number lost there comes beside it", async () => {
    const { service, program } = bench();
    await program.signIn();
    service.growLog(2n);
    const none = { status: "no_list" } as const;
    expect(await program.list({ base: { log_id: "log-1", list_seq: 2n } })).toEqual(none);
    service.restore({ log: service.moment().log }, { log: "log-2" });
    expect(await program.list()).toEqual(none);
    service.growLog(3n);
    expect(await program.list({ base: { log_id: "log-2", list_seq: 3n } })).toEqual(none);
    expect(service.gaps(SESSION).at(-1)).toEqual(lost(0));
    expect(await program.list()).toEqual(none);
    service.growLog(4n);
    expect(await program.list({ base: { log_id: "log-2", list_seq: 4n } })).toEqual(none);
    expect(service.gaps(SESSION).at(-1)).toMatchObject({ open_start: true });
    await program.stored({ whole: true, add: [B] });
    expect(await program.list()).toMatchObject({ status: "changed", list: { topics: [B] } });
  });
});
