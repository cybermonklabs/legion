import { describe, expect, test } from "bun:test";
import {
  A,
  at,
  B,
  bench,
  C,
  digest,
  HOUR,
  lost,
  numbers,
  Program,
  rightsTo,
  rules,
  SESSION,
  START,
  TRY_AGAIN,
} from "../../test/native/session-mail/bench";

describe("a store set back to an earlier moment", () => {
  test("the log under a new id: the list goes back above, and no ended topic returns", async () => {
    const { service, program } = bench();
    const { log_id, list_seq } = await program.signIn([A, B]);
    const earlier = service.moment();
    await program.stored({ start: false, base: { log_id, list_seq }, remove: [A] });
    service.restore({ log: earlier.log }, { log: "log-2" });
    expect(service.gaps(SESSION)).toEqual([]);
    expect(await program.known()).toMatchObject({ log_id: "log-2", list_seq: 2n, gaps: true });
    const changed = { status: "changed", list: { log_id: "log-2", list_seq: 2n, topics: [B] } };
    expect(await program.list({ base: { log_id, list_seq: 2n } })).toMatchObject(changed);
    expect(service.gaps(SESSION)).toEqual([lost(0)]);
  });

  test("the log under its own id: every call waits for the old number, then the list goes above it", async () => {
    const { service, program, store } = bench();
    const { log_id, list_seq } = await program.signIn();
    const earlier = service.moment();
    store(1);
    await program.stored({ start: false, base: { log_id, list_seq }, add: [B] });
    service.restore({ log: earlier.log });
    const base = { log_id, list_seq: 3n };
    expect(await program.list({ start: false, base })).toEqual(TRY_AGAIN);
    expect(await program.mail()).toEqual(TRY_AGAIN);
    expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
    service.growLog(3n);
    expect(await program.list({ start: false, base })).toMatchObject({
      status: "changed",
      list: { list_seq: 4n, topics: [A, B] },
    });
    expect(service.gaps(SESSION)).toEqual([lost(0)]);
  });

  test("the records alone: the log's list counts, the place is the old one, and a start is asked for", async () => {
    const { service, program, store } = bench();
    const { log_id, list_seq } = await program.signIn();
    store(1);
    await program.page();
    const earlier = service.moment();
    service.hostHandled(SESSION, digest(1));
    await program.receipt({ place: at(1, 2) });
    await program.stored({ start: false, base: { log_id, list_seq }, add: [B] });
    service.restore({ records: earlier.records }, { records: "records-2" });
    expect(await program.known()).toMatchObject({
      list_seq: 3n,
      gaps: true,
      replaces_wanted: true,
    });
    expect(await program.page()).toMatchObject({ copies: [{ seq: 1n }] });
    const base = { log_id, list_seq: 3n };
    expect((await program.stored({ base })).list.topics).toEqual([A, B]);
    expect((await program.known()).replaces_wanted).toBe(false);
    expect(service.gaps(SESSION)).toEqual([lost(0)]);
  });

  test("the records from before the session: its record is lost and not taken for a new session's", async () => {
    const { service, program } = bench();
    const earlier = service.moment();
    await program.signIn();
    service.restore({ records: earlier.records });
    expect(await program.known()).toMatchObject({
      list_seq: 1n,
      gaps: true,
      replaces_wanted: true,
    });
  });

  test("an own end that the records lost still stands in the log", async () => {
    const { service, program } = bench();
    const { list_id } = await program.signIn();
    const earlier = service.moment();
    await program.end(list_id);
    service.restore({ records: earlier.records });
    expect((await program.known()).list_seq).toBeNull();
    expect(await program.list()).toEqual({ status: "no_list" });
  });

  test("both under their own ids: the older list stays in force until the lost one comes whole", async () => {
    const { service, clock, program } = bench();
    const { log_id, list_seq } = await program.signIn();
    const { log, records } = service.moment();
    await program.stored({ start: false, base: { log_id, list_seq }, add: [B] });
    service.restore({ log, records });
    expect(await program.known()).toMatchObject({ list_seq: 1n, gaps: false });
    const base = { log_id, list_seq: 2n };
    expect(await program.list({ base })).toEqual(TRY_AGAIN);
    service.growLog(2n);
    expect(await program.list({ base })).toEqual({ status: "no_list" });
    expect(await program.list({ base })).toEqual({ status: "no_list" });
    expect(service.gaps(SESSION)).toEqual([lost(0)]);
    const other = new Program(service, clock, "program-2");
    expect(await other.list()).toMatchObject({ status: "changed", list: { list_seq: 1n } });
    expect(await program.stored({ whole: true, base, add: [A, B] })).toMatchObject({
      list: { list_seq: 3n, topics: [A, B] },
    });
    expect(await other.list({ whole: true, base, add: [C] })).toMatchObject({ status: "changed" });
  });

  test("both under new ids: no base counts until one program has stored its whole list", async () => {
    const { service, clock, program } = bench();
    const { log_id, list_seq } = await program.signIn();
    const { log, records } = service.moment();
    service.restore({ log, records }, { log: "log-2", records: "records-2" });
    expect(await program.known()).toMatchObject({ log_id: "log-2", list_seq: 1n, gaps: true });
    expect(await program.list()).toEqual({ status: "no_list" });
    expect(await program.list({ base: { log_id, list_seq } })).toEqual({ status: "no_list" });
    expect(await program.stored({ whole: true, add: [B] })).toMatchObject({
      list: { log_id: "log-2", list_seq: 2n, topics: [B] },
    });
    const other = new Program(service, clock, "program-2");
    expect(await other.list()).toMatchObject({ status: "changed", list: { topics: [B] } });
    expect(service.gaps(SESSION)).toEqual([lost(0)]);
  });

  test("the mailboxes: a noted number keeps the place up to it, and a second loss keeps nothing", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    for (const n of [1, 2, 3]) store(n);
    const { mailboxes } = service.moment();
    await program.page();
    for (const n of [1, 2, 3]) service.hostHandled(SESSION, digest(n));
    await program.receipt({ place: at(3, 4) });
    service.restore({ mailboxes }, { mailboxes: "mailbox-2" }, 2n);
    expect(numbers(await program.page())).toEqual([3]);
    expect(service.place(SESSION)).toEqual(at(2, 3));
    service.restore({ mailboxes }, { mailboxes: "mailbox-3" }, 2n);
    service.restore({ mailboxes }, { mailboxes: "mailbox-4" }, 2n);
    expect(numbers(await program.page())).toEqual([1, 2, 3]);
    expect(service.place(SESSION)).toEqual(at(0, 0));
  });

  test("the log alone: copies and places of the log before keep its name, and a message can come twice", async () => {
    const { service, program, store } = bench();
    const { log_id, list_seq } = await program.signIn();
    store(1);
    service.restore({ log: service.moment().log }, { log: "log-2" });
    await program.list({ base: { log_id, list_seq } });
    await program.stored({ base: { log_id: "log-2", list_seq: 1n } });
    store(2);
    service.copyAgain(SESSION, digest(1));
    const { log_id: now, copies } = await program.page();
    expect(now).toBe("log-2");
    expect(copies).toMatchObject([
      { ...at(1, 2), message_id: digest(1) },
      { ...at(2, 4, "log-2"), message_id: digest(2) },
      { ...at(3, 2, "log-2"), message_id: digest(1), before: 2n },
    ]);
    service.hostHandled(SESSION, digest(1));
    const handled = { log_id: "log-1", log_seq: 2n, message_id: digest(1) };
    expect(await program.receipt({ log_id: "log-2", place: at(1, 2), handled })).toEqual(at(1, 2));
    expect(service.broken).toEqual([]);
  });

  test("the mailboxes take no old id, since the contract gives each loss a new one", () => {
    const { service } = bench();
    expect(() => service.restore({ mailboxes: service.moment().mailboxes })).toThrow("new id");
  });
});
describe("review: a store set back to an earlier moment", () => {
  test("a base that names a lost list holds every repair write until the log has reached it", async () => {
    const { service, program } = bench();
    const first = await program.signIn();
    const { log } = service.moment();
    const second = await program.stored({ start: false, base: first, add: [B] });
    const { records } = service.moment();
    await program.stored({ start: false, base: second.list, add: [C] });
    service.restore({ log, records });
    service.growLog(2n);
    const base = { log_id: "log-1", list_seq: 3n };
    expect(await program.list({ start: false, base })).toEqual(TRY_AGAIN);
    expect(service.snapshot().log.last).toBe(2n);
  });

  test("a recovery that cannot write its gap keeps the proof that the record is missing", async () => {
    const { service, program } = bench();
    const { records } = service.moment();
    await program.signIn();
    service.restore({ records }, { records: "records-2" });
    service.settings.canNoteGaps = false;
    expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
    service.settings.canNoteGaps = true;
    expect(await program.known()).toMatchObject({ gaps: true, replaces_wanted: true });
    expect(service.gaps(SESSION)).toEqual([lost(0)]);
  });

  test("both stores from before the session's record still ask for the whole list", async () => {
    const { service, program } = bench();
    const { records } = service.moment();
    const first = await program.signIn();
    const { log } = service.moment();
    await program.stored({ start: false, base: first, add: [B] });
    service.restore({ log, records }, { log: "log-2", records: "records-2" });
    expect(await program.list()).toEqual({ status: "no_list" });
    expect(service.gaps(SESSION)).toEqual([lost(0)]);
  });

  test("at the same running number the finished copy of the records counts, not the entry in the log", async () => {
    const { service, program } = bench();
    const first = await program.signIn();
    const initial = service.moment();
    await program.stored({ start: false, base: first, add: [B] });
    const { records } = service.moment();
    service.restore({ log: initial.log, records: initial.records });
    await program.stored({ start: false, base: first, add: [C] });
    service.restore({ records });
    await program.known();
    expect(service.list(SESSION)?.topics).toEqual([A, B]);
  });
});
