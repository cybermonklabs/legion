import { describe, expect, test } from "bun:test";
import {
  A,
  B,
  bench,
  digest,
  listAt,
  Program,
  SESSION,
  TRY_AGAIN,
} from "../../test/native/session-mail/bench";
import type { SessionService } from "../../test/native/session-mail/service";

const FULL = { ...TRY_AGAIN, gaps_full: true as const };

function fill(service: SessionService, count = 32) {
  return Array.from({ length: count }, () => service.noteGap(SESSION, { kind: "went_back" }));
}

describe("a record without room for a gap", () => {
  test("each call that owes one says so and writes nothing, and the page has the recorded gaps alone", async () => {
    const { service, program, store } = bench();
    const base = await program.signIn();
    store(1);
    const handled = { log_id: "log-1", log_seq: 2n, message_id: digest(1) };
    await program.receipt({ handled });
    const gaps = fill(service);
    service.restore({ log: service.moment().log }, { log: "log-2" });
    const before = service.moment();
    expect(await program.list({ base })).toEqual(FULL);
    expect(await program.refuse(1)).toEqual(FULL);
    expect(await program.receipt({ log_id: "log-2" })).toEqual(FULL);
    expect((await program.beat()).mail).toEqual({
      state: "unknown",
      retry_after_ms: 1_000,
      gaps_full: true,
    });
    expect(await program.page()).toEqual({
      mailbox_id: "mailbox-1",
      log_id: "log-2",
      through: new Map(),
      more: false,
      retry_after_ms: 1_000,
      gaps_full: true,
      gaps,
      given_again: [],
      copies: [],
    });
    expect(service.moment()).toEqual(before);
    await program.receipt({ log_id: "log-2", gaps });
    expect(await program.page()).toMatchObject({ gaps: [{ kind: "lost" }], copies: [{ seq: 1n }] });
    await program.stored({ base });
  });

  test("while nothing is owed 32 gaps come in an ordinary page", async () => {
    const { service, program, store } = bench();
    await program.signIn();
    store(1);
    const gaps = fill(service);
    const page = await program.page();
    expect(page).toMatchObject({ gaps, copies: [{ seq: 1n }] });
    expect(page).not.toHaveProperty("gaps_full");
    expect(await program.known()).toMatchObject({ gaps: true });
  });

  test("32 gaps come alone in place of `no_list`, before a list and after an own end", async () => {
    const { service, program } = bench();
    expect(await program.mail()).toEqual({ code: "no_list" });
    const alone = { gaps_full: true, through: new Map(), copies: [], retry_after_ms: 1_000 };
    const first = fill(service);
    expect(await program.page()).toEqual(expect.objectContaining({ ...alone, gaps: first }));
    await program.receipt({ gaps: first });
    const { list_id } = await program.signIn();
    await program.end(list_id);
    const second = fill(service);
    expect(await program.page()).toEqual(expect.objectContaining({ ...alone, gaps: second }));
    await program.receipt({ gaps: second.slice(0, 1) });
    expect(await program.mail()).toEqual({ code: "no_list" });
  });

  test("an open gap of the same mailbox makes room, and one of another mailbox does not", async () => {
    const { service, program } = bench();
    await program.signIn();
    fill(service, 30);
    service.noteGap(SESSION);
    service.noteGap(SESSION);
    service.restore({ log: service.moment().log }, { log: "log-2" });
    expect(await program.known()).toMatchObject({ gaps: true });
    expect(service.gaps(SESSION)).toHaveLength(32);
    service.restore({ mailboxes: service.moment().mailboxes }, { mailboxes: "mailbox-2" });
    expect((await program.beat()).mail).toMatchObject({ state: "unknown", gaps_full: true });
  });

  test("a record that cannot be written has no room to speak of", async () => {
    const { service, program } = bench();
    const base = await program.signIn();
    fill(service);
    service.restore({ log: service.moment().log }, { log: "log-2" });
    service.settings.canNoteGaps = false;
    expect(await program.list({ base })).toEqual(TRY_AGAIN);
    expect(await program.mail()).toEqual(TRY_AGAIN);
    expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
  });

  test("a list that is still to go back in gives no page, also where its gap was the 32nd", async () => {
    const { service, program } = bench();
    const { log } = service.moment();
    await program.signIn();
    fill(service, 31);
    service.restore({ log });
    expect(await program.mail()).toEqual(TRY_AGAIN);
    expect(service.gaps(SESSION)).toHaveLength(32);
    service.growLog(1n);
    expect((await program.page()).gaps).toHaveLength(32);
  });

  test("a number far too high at a start says that its gap has no room", async () => {
    const { service, program } = bench();
    await program.signIn();
    fill(service);
    expect(await program.list({ base: listAt(1_000_002, 0) })).toEqual(FULL);
    expect(await program.list({ start: false, base: listAt(1_000_002, 0) })).toMatchObject({
      status: "changed",
    });
  });
});

describe("a gap that only the write of a list owes", () => {
  async function wished(standsInLog: boolean) {
    const all = bench();
    const first = await all.program.signIn();
    const early = all.service.moment();
    const { list: second } = await all.program.stored({ start: false, base: first, add: [B] });
    const late = all.service.moment();
    const { list: base } = await all.program.stored({ start: false, base: second });
    all.service.restore({ log: early.log, records: (standsInLog ? early : late).records });
    all.service.growLog(3n);
    expect(await all.program.list({ base })).toEqual({ status: "no_list" });
    await all.program.receipt({ gaps: all.service.gaps(SESSION) });
    fill(all.service);
    return { ...all, first };
  }

  test("a list that the log lacks stays where it is while its gap has no room", async () => {
    const { service, program } = await wished(false);
    service.topic(A, { refused: "no_right" });
    expect((await program.beat()).mail).toMatchObject({ state: "unknown", gaps_full: true });
    expect(service.moment().log.last).toBe(3n);
  });

  test("a list that ends the wish for a whole one is not stored while its gap has no room", async () => {
    const { service, clock, first } = await wished(true);
    const other = new Program(service, clock, "program-2");
    expect(await other.list({ base: first })).toEqual(FULL);
    expect(service.moment().log.last).toBe(3n);
    await other.receipt({ gaps: service.gaps(SESSION).slice(0, 1) });
    expect(await other.stored({ base: first })).toMatchObject({ gap: { kind: "lost" } });
  });
});
