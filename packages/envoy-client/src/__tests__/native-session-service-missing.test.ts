import { expect, test } from "bun:test";
import {
  A,
  at,
  B,
  bench,
  C,
  HOUR,
  openLost,
  Program,
  SESSION,
  TRY_AGAIN,
} from "../../test/native/session-mail/bench";

test("a list that fan-out has passed without reading it goes in again, with one gap", async () => {
  const { service, program } = bench();
  const base = await program.signIn();
  const { log, records, fanout } = service.moment();
  await program.stored({ start: false, base, add: [B] });
  service.growLog(5n);
  const later = service.moment();
  service.restore({ log, records, fanout });
  const { list } = await program.stored({ start: false, base, add: [C] });
  const { list_id } = list;
  expect(await program.known()).toMatchObject({ list_seq: 2n, list_read: true, gaps: false });
  service.restore({ fanout: later.fanout });
  for (let call = 0; call < 2; call += 1) {
    expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
    expect(await program.mail()).toEqual(TRY_AGAIN);
    expect(await program.list()).toEqual(TRY_AGAIN);
    expect(service.gaps(SESSION)).toEqual([openLost(0)]);
  }
  for (const id of [list_id, "list-9"]) expect(await program.end(id)).toEqual(TRY_AGAIN);
  expect(service.moment().log.last).toBe(2n);
  service.growLog(5n);
  expect(await program.known()).toMatchObject({ list_seq: 6n, list_read: true });
  expect(service.list(SESSION)?.topics).toEqual([A, C]);
  expect(service.gaps(SESSION)).toEqual([openLost(0)]);
});

test("a list that the log has lost before fan-out read it goes in again once fan-out has passed its number", async () => {
  const { service, program } = bench();
  const base = await program.signIn();
  const { log } = service.moment();
  service.holdFanout(true);
  await program.stored({ start: false, base, add: [B] });
  service.restore({ log });
  service.growLog(2n);
  expect(await program.known()).toMatchObject({ list_seq: 2n, list_read: false, gaps: false });
  expect((await program.page()).gaps).toEqual([]);
  expect(service.moment().log.last).toBe(2n);
  service.holdFanout(false);
  expect(await program.known()).toMatchObject({ list_seq: 3n, list_read: true, gaps: true });
  expect(service.list(SESSION)?.topics).toEqual([A, B]);
});

test("a list that went back into the log is read once fan-out has come to its new number", async () => {
  const { service, program, store } = bench();
  const first = await program.signIn();
  const { log } = service.moment();
  const { list: base } = await program.stored({ start: false, base: first, add: [B] });
  service.holdFanout(true);
  service.restore({ log });
  service.growLog(2n);
  expect(await program.list({ start: false, base })).toEqual(TRY_AGAIN);
  expect(await program.known()).toMatchObject({ list_seq: 3n, list_read: false });
  service.holdFanout(false);
  expect(await program.known()).toMatchObject({ list_seq: 3n, list_read: true });
  expect(store(1)).toBe(1n);
  expect(await program.page()).toMatchObject({ gaps: [openLost(0)], copies: [{ list_seq: 3n }] });
});

test("a list that goes back rests on the entry that the log still has, so fan-out tells nothing", async () => {
  const { service, program, store } = bench();
  const first = await program.signIn();
  const { log } = service.moment();
  service.holdFanout(true);
  const { list: base } = await program.stored({ start: false, base: first, add: [B] });
  await program.stored({ start: false, base, add: [C] });
  service.restore({ log });
  service.growLog(3n);
  service.holdFanout(false);
  expect(await program.known()).toMatchObject({ list_seq: 4n, list_read: true, gaps: true });
  expect(store(1)).toBe(1n);
  expect((await program.page()).gaps).toEqual([openLost(0)]);
});

test("the renewal after 6 hours finds a list that the log alone has lost, and no call before it", async () => {
  const { service, program, pass } = bench();
  const { log } = service.moment();
  await program.signIn();
  service.restore({ log });
  await pass(6 * HOUR);
  expect(await program.known()).toMatchObject({ list_seq: 1n, list_read: true, gaps: false });
  service.growLog(1n);
  expect(await program.known()).toMatchObject({ list_seq: 2n, list_read: true, gaps: true });
  expect(service.gaps(SESSION)).toEqual([openLost(6 * HOUR)]);
});

test("a list that went back in and stands lower in the log again is found by a write alone", async () => {
  const { service, program } = bench();
  const { log: empty } = service.moment();
  const base = await program.signIn();
  const { log } = service.moment();
  service.restore({ log: empty });
  service.growLog(1n);
  expect(await program.list({ start: false, base })).toEqual(TRY_AGAIN);
  service.restore({ log });
  service.growLog(2n);
  expect(await program.known()).toMatchObject({ list_seq: 2n, list_read: true });
  expect(service.moment().log.last).toBe(2n);
  expect(await program.list({ start: false, base: { ...base, list_seq: 2n } })).toEqual(TRY_AGAIN);
  expect(await program.known()).toMatchObject({ list_seq: 3n, list_read: true });
});

test("the renewal waits its 6 hours", async () => {
  const { service, program, pass } = bench();
  const { log } = service.moment();
  await program.signIn();
  service.restore({ log });
  service.growLog(1n);
  await pass(6 * HOUR - 1);
  expect(await program.known()).toMatchObject({ list_seq: 1n, list_read: true, gaps: false });
});

test("a list on its way back into the log stays so when fan-out's store comes back older", async () => {
  const { service, program } = bench();
  const base = await program.signIn();
  const { log, fanout } = service.moment();
  service.holdFanout(true);
  service.growLog(8n);
  await program.stored({ start: false, base, add: [B] });
  service.restore({ log });
  service.growLog(9n);
  service.holdFanout(false);
  service.restore({ log });
  for (const store of [{}, { fanout }]) {
    service.restore(store);
    expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
    expect(service.gaps(SESSION)).toEqual([openLost(0)]);
  }
  service.growLog(9n);
  expect(await program.known()).toMatchObject({ list_seq: 10n, list_read: true });
  expect(service.gaps(SESSION)).toEqual([openLost(0)]);
});

test("a base that an old entry of the log still has is lost all the same", async () => {
  const { service, program } = bench();
  const first = await program.signIn();
  const { log, records, fanout } = service.moment();
  service.growLog(5n);
  const { list: base } = await program.stored({ start: false, base: first, add: [B] });
  const later = service.moment();
  service.restore({ log, records, fanout });
  const { list: second } = await program.stored({ start: false, base: first, add: [C] });
  await program.stored({ start: false, base: second, add: [B] });
  service.holdFanout(true);
  service.restore({ log: later.log });
  expect(await program.list({ base })).toEqual({ status: "no_list" });
  expect(service.gaps(SESSION)).toEqual([openLost(0)]);
});

test("while fan-out has no place in the log's new identity, no list is taken and none goes back", async () => {
  const { service, program } = bench();
  const { log: empty } = service.moment();
  const { list_id, write } = await program.signIn();
  for (const [log, id] of [
    [service.moment().log, "log-2"],
    [empty, "log-3"],
  ] as const) {
    service.holdFanout(true);
    service.restore({ log }, { log: id });
    const { last } = service.moment().log;
    const base = { log_id: id, list_seq: 1n, write };
    expect(await program.list()).toEqual(TRY_AGAIN);
    expect(await program.list({ start: false, base, add: [B] })).toEqual(TRY_AGAIN);
    expect(await program.end(list_id)).toEqual(TRY_AGAIN);
    expect((await program.beat()).mail?.state).toBe(log === empty ? "unknown" : "known");
    expect(service.moment().log.last).toBe(last);
    service.holdFanout(false);
    expect(await program.known()).toMatchObject({ log_id: id, list_seq: 1n, list_read: true });
  }
});

test("a receipt and a refusal are answered while a list goes back", async () => {
  const { service, program, store } = bench();
  const base = await program.signIn();
  store(1);
  store(2);
  const { log } = service.moment();
  service.holdFanout(true);
  service.growLog(8n);
  await program.stored({ start: false, base, add: [B] });
  service.restore({ log });
  service.growLog(9n);
  service.holdFanout(false);
  service.restore({ log });
  expect(await program.mail()).toEqual(TRY_AGAIN);
  expect(await program.receipt({ place: at(1, 2) })).toEqual(at(1, 2));
  expect(await program.refuse(2)).toBe("refused");
  expect(service.moment().log.last).toBe(3n);
});

test("a base above a list that goes back in waits like every other call", async () => {
  const { service, program, clock } = bench();
  const base = await program.signIn();
  const { log, records, fanout } = service.moment();
  const { list: second } = await program.stored({ start: false, base, add: [B] });
  service.growLog(10n);
  const later = service.moment();
  const { list: third } = await program.stored({ start: false, base: second, add: [C] });
  service.restore({ log, records, fanout });
  await new Program(service, clock, "program-2").stored({ base, add: [C] });
  service.restore({ fanout: later.fanout });
  expect((await program.beat()).mail).toEqual({ state: "unknown", retry_after_ms: 1_000 });
  expect(await program.list({ start: false, base: third })).toEqual(TRY_AGAIN);
  service.growLog(third.list_seq);
  expect(await program.list({ start: false, base: third })).toMatchObject({
    status: "changed",
    list: { list_seq: third.list_seq + 1n, topics: [A, C] },
  });
  expect(service.gaps(SESSION)).toMatchObject([{ kind: "lost", open_start: true }]);
});

test("while the session's own end goes back in, its calls wait", async () => {
  const { service, program } = bench();
  const base = await program.signIn();
  const { log, records, fanout } = service.moment();
  await program.stored({ start: false, base, add: [B] });
  service.growLog(5n);
  const later = service.moment();
  service.restore({ log, records, fanout });
  await program.end(base.list_id);
  service.restore({ fanout: later.fanout });
  for (let call = 0; call < 2; call += 1) {
    expect(await program.mail()).toEqual(TRY_AGAIN);
    expect(await program.list({ start: false, base })).toEqual(TRY_AGAIN);
  }
  service.growLog(5n);
  expect(await program.mail()).toEqual({ code: "no_list" });
  expect(await program.list({ start: false, base })).toEqual({ status: "no_list" });
});

test("a record whose 32nd gap is that of an own end gives no page until the end stands again", async () => {
  const { service, program } = bench();
  const base = await program.signIn();
  const { log, records, fanout } = service.moment();
  await program.stored({ start: false, base, add: [B] });
  service.growLog(5n);
  const later = service.moment();
  service.restore({ log, records, fanout });
  await program.end(base.list_id);
  for (let noted = 0; noted < 31; noted += 1) service.noteGap(SESSION, { kind: "went_back" });
  service.restore({ fanout: later.fanout });
  for (let call = 0; call < 2; call += 1) {
    expect(await program.mail()).toEqual(TRY_AGAIN);
    expect(service.gaps(SESSION)).toHaveLength(32);
  }
  service.growLog(5n);
  expect(await program.page()).toMatchObject({ gaps_full: true, gaps: service.gaps(SESSION) });
});
