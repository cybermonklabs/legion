import { expect, test } from "bun:test";
import {
  A,
  B,
  bench,
  C,
  HOUR,
  openLost,
  SESSION,
  TRY_AGAIN,
} from "../../test/native/session-mail/bench";

test("a held fan-out copies queued messages by each list in log order", async () => {
  const { service, program, store } = bench();
  const base = await program.signIn();
  service.holdFanout(true);
  expect(store(1)).toBeUndefined();
  const changed = await program.stored({ start: false, base, add: [B] });
  expect(changed.list.list_seq).toBe(3n);
  expect(store(2)).toBeUndefined();
  expect(await program.known()).toMatchObject({ list_seq: 3n, list_read: false });
  service.holdFanout(false);
  const page = await program.page();
  expect(page.copies.map(({ seq, log_seq, list_seq }) => ({ seq, log_seq, list_seq }))).toEqual([
    { seq: 1n, log_seq: 2n, list_seq: 1n },
    { seq: 2n, log_seq: 4n, list_seq: 3n },
  ]);
  expect(program.live().map((copy) => ("list_seq" in copy ? copy.list_seq : undefined))).toEqual([
    1n,
    3n,
  ]);
  expect(await program.known()).toMatchObject({ list_seq: 3n, list_read: true });
  expect(service.list(SESSION)?.topics).toEqual([A, B]);
});

/** @internal Both stores went back to list 1 under their own identities, after fan-out had read list 2, which adds B. */
async function lostSecond() {
  const all = bench();
  const first = await all.program.signIn();
  const { log, records } = all.service.moment();
  const { list: second } = await all.program.stored({ start: false, base: first, add: [B] });
  all.service.restore({ log, records });
  return { ...all, first, second };
}

test("after a loss in both stores fan-out copies by the lost list, until the older one is written again", async () => {
  const { service, program, store, pass } = await lostSecond();
  service.growLog(2n);
  expect(await program.known()).toMatchObject({ list_seq: 1n, list_read: false, gaps: true });
  store(1);
  await pass(59_999);
  expect(await program.known()).toMatchObject({ list_seq: 1n, list_read: false });
  await pass(1);
  const older = service.moment().log.lists.get(SESSION);
  expect(await program.known()).toMatchObject({ list_seq: 1n, list_read: true, gaps: true });
  const renewed = service.moment().log.lists.get(SESSION);
  expect(renewed?.write_id).not.toBe(older?.write_id);
  expect(renewed?.count).toBe((older?.count ?? 0n) + 1n);
  expect(service.list(SESSION)?.topics).toEqual([A]);
  store(2);
  expect((await program.page()).copies.map(({ list_seq }) => list_seq)).toEqual([2n, 1n]);
});

test("a list that was written again is still the one that was first written", async () => {
  const { service, program, pass, first, second } = await lostSecond();
  service.growLog(2n);
  await program.known();
  await pass(60_000);
  await program.known();
  const { last } = service.moment().log;
  expect(await program.known()).toMatchObject({ list_seq: 1n, list_read: true });
  expect(service.moment().log.last).toBe(last);
  expect(await program.list({ base: second })).toEqual({ status: "no_list" });
  expect(await program.stored({ start: false, base: first, add: [C] })).toMatchObject({
    list: { topics: [A, C] },
  });
});

test("a message at a number that fan-out has read already is not copied", async () => {
  const { store } = await lostSecond();
  expect(store(1)).toBeUndefined();
  expect(store(2)).toBe(1n);
});

test("a whole list in the first minute takes the place of the older one, which is not written again", async () => {
  const { service, program, pass, second } = await lostSecond();
  service.growLog(2n);
  expect(await program.list({ base: second })).toEqual({ status: "no_list" });
  await program.stored({ whole: true, base: second, add: [A, B] });
  await pass(120_000);
  expect(await program.known()).toMatchObject({ list_seq: 3n, list_read: true });
  expect(service.list(SESSION)?.topics).toEqual([A, B]);
});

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
  expect(await program.end(list_id)).toEqual(TRY_AGAIN);
  expect(service.moment().log.last).toBe(2n);
  service.growLog(5n);
  expect(await program.known()).toMatchObject({ list_seq: 6n, list_read: true });
  expect(service.list(SESSION)?.topics).toEqual([A, C]);
  expect(service.gaps(SESSION)).toEqual([openLost(0)]);
});

test("fan-out begins a log of a new identity at the end that it had when it came back", async () => {
  const { service, program, store } = bench();
  expect(store(1)).toBeUndefined();
  await program.signIn();
  const { log } = service.moment();
  service.restore({ log }, { log: "log-2" });
  expect(await program.known()).toMatchObject({ list_seq: 2n, list_read: true });
  expect((await program.page()).copies).toEqual([]);
  expect(program.live()).toEqual([]);
  store(2);
  expect((await program.page()).copies).toHaveLength(1);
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
  const { service, program } = bench();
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
});

test("the renewal after 6 hours finds a list that the log alone has lost, and no call before it", async () => {
  const { service, program, pass } = bench();
  const { log } = service.moment();
  await program.signIn();
  service.restore({ log });
  service.growLog(1n);
  await pass(6 * HOUR - 1);
  expect(await program.known()).toMatchObject({ list_seq: 1n, list_read: true, gaps: false });
  await pass(1);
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
  const { log_id } = base;
  expect(await program.list({ start: false, base: { log_id, list_seq: 2n } })).toEqual(TRY_AGAIN);
  expect(await program.known()).toMatchObject({ list_seq: 3n, list_read: true });
});

test("a new identity of fan-out's store is a loss that is told once", async () => {
  const { service, program, pass } = bench();
  await program.signIn();
  await pass(1_000);
  const { fanout } = service.moment();
  service.restore({ fanout }, { fanout: "fanout-2" });
  expect(await program.known()).toMatchObject({ list_seq: 1n, list_read: true, gaps: true });
  const gaps = service.gaps(SESSION);
  expect(gaps).toEqual([openLost(1_000)]);
  await program.receipt({ gaps });
  expect(await program.known()).toMatchObject({ gaps: false });
});

test("a list that is renewed for three days is still the one by which fan-out copies", async () => {
  const { program, store, pass } = bench();
  await program.signIn();
  for (let hour = 0; hour < 74; hour += 1) {
    await pass(HOUR);
    await program.known();
  }
  expect(store(1)).toBe(1n);
});

test("a lost list that only a base names is waited for a minute too, then the older one is written again", async () => {
  const { service, program, pass } = bench();
  const first = await program.signIn();
  const { log, records } = service.moment();
  service.holdFanout(true);
  const { list: base } = await program.stored({ start: false, base: first, add: [B] });
  service.restore({ log, records });
  service.holdFanout(false);
  expect(await program.known()).toMatchObject({ list_seq: 1n, list_read: true, gaps: false });
  expect(await program.list({ base })).toEqual({ status: "no_list" });
  service.growLog(2n);
  await pass(59_999);
  expect(await program.known()).toMatchObject({ list_seq: 1n, gaps: true });
  await pass(1);
  expect(await program.known()).toMatchObject({ list_seq: 1n, list_read: true, gaps: true });
  expect(service.moment().log.last).toBe(3n);
});
