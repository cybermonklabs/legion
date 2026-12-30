import { expect, test } from "bun:test";
import {
  A,
  B,
  bench,
  C,
  HOUR,
  lost,
  noList,
  openLost,
  Program,
  SESSION,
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
  expect(await program.list({ base: second })).toEqual(noList(1));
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
  expect(await program.list({ base: second })).toEqual(noList(1));
  await program.stored({ whole: true, base: second, add: [A, B] });
  await pass(120_000);
  expect(await program.known()).toMatchObject({ list_seq: 3n, list_read: true });
  expect(service.list(SESSION)?.topics).toEqual([A, B]);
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

test("in a log of a new identity fan-out goes on with the messages that it had not read", async () => {
  const { service, program, store, pass } = bench();
  await program.signIn();
  store(1);
  service.holdFanout(true);
  store(2);
  await pass(60_000);
  store(3);
  const { log } = service.moment();
  store(4);
  service.restore({ log }, { log: "log-2" });
  service.holdFanout(false);
  const { copies } = await program.page();
  expect(copies.map(({ log_seq }) => log_seq)).toEqual([2n, 3n, 4n]);
});

for (const records_id of ["records-1", "records-2"])
  test(`a list under a new identity of the log proves no loss of the one that fan-out read before, with ${records_id}`, async () => {
    const { service, program, store } = bench();
    const { log, records } = service.moment();
    const base = await program.signIn();
    service.restore({ log, records }, { log: "log-2", records: records_id });
    await program.known();
    await program.receipt({ gaps: service.gaps(SESSION) });
    await program.stored({ whole: true, base, add: [A] });
    const told = service.gaps(SESSION);
    store(1);
    expect((await program.page()).copies).toHaveLength(1);
    expect(service.gaps(SESSION)).toEqual(told);
  });

test("in a log of a new identity that ends below fan-out's place each new message has its copy", async () => {
  const { service, program, store } = bench();
  await program.signIn();
  const { log } = service.moment();
  for (const n of [1, 2, 3]) store(n);
  service.holdFanout(true);
  service.restore({ log }, { log: "log-2" });
  store(4);
  service.holdFanout(false);
  expect((await program.page()).copies.map(({ log_id, log_seq }) => [log_id, log_seq])).toEqual([
    ["log-1", 2n],
    ["log-1", 3n],
    ["log-1", 4n],
    ["log-2", 2n],
  ]);
});

test("a gap that fan-out still owes goes in under a new identity of the log too", async () => {
  const { service, program, store } = bench();
  const base = await program.signIn();
  const { log, records } = service.moment();
  await program.stored({ start: false, base, add: [B] });
  service.restore({ log, records });
  service.growLog(2n);
  await program.stored({ start: false, base, add: [C] });
  service.restore({ log: service.moment().log }, { log: "log-2" });
  store(1);
  const types = service
    .moment()
    .mailboxes.entries.get(SESSION)
    ?.map(({ type }) => type);
  expect(types).toEqual(["gap", "copy"]);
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
  expect(await program.list({ base })).toEqual(noList(1));
  service.growLog(2n);
  await pass(59_999);
  expect(await program.known()).toMatchObject({ list_seq: 1n, gaps: true });
  await pass(1);
  expect(await program.known()).toMatchObject({ list_seq: 1n, list_read: true, gaps: true });
  expect(service.moment().log.last).toBe(3n);
});

test("fan-out that reads a message anew copies it no second time", async () => {
  const { service, program, store } = bench();
  await program.signIn();
  const { fanout } = service.moment();
  store(1);
  service.restore({ fanout });
  expect((await program.page()).copies).toHaveLength(1);
  expect(program.live()).toHaveLength(1);
});

test("a base above the name of a renewed list is a loss of its own, also at the number where that one stands", async () => {
  const { service, program, clock, pass } = bench();
  const first = await program.signIn();
  const { log, records } = service.moment();
  service.holdFanout(true);
  const { list: second } = await program.stored({ start: false, base: first, add: [B] });
  const { list: third } = await program.stored({ start: false, base: second, add: [C] });
  service.restore({ log, records });
  expect(await program.list({ base: second })).toEqual(noList(1));
  service.growLog(2n);
  await pass(60_000);
  expect(await program.known()).toMatchObject({ list_seq: 1n, gaps: true });
  expect(service.moment().log.last).toBe(3n);
  await program.receipt({ gaps: service.gaps(SESSION) });
  const other = new Program(service, clock, "program-2");
  expect(await other.list({ base: third })).toEqual(noList(1));
  expect(service.gaps(SESSION)).toEqual([openLost(60_000)]);
});

for (const later of [false, true]) {
  test(`a list that was not written on the one that fan-out had read has a gap before its first copy, ${later ? "also after a further list" : "and one alone"}`, async () => {
    const { service, program, store } = bench();
    const first = await program.signIn();
    const { log, records } = service.moment();
    service.holdFanout(true);
    service.growLog(2n);
    const { list: base } = await program.stored({ start: false, base: first, add: [B] });
    const other = service.moment();
    service.restore({ log, records });
    await program.stored({ start: false, base: first, add: [C] });
    service.holdFanout(false);
    expect(await program.known()).toMatchObject({ list_seq: 2n, list_read: true, gaps: false });
    service.restore({ log: other.log, records: other.records });
    if (later) await program.stored({ start: false, base, add: [C] });
    expect(await program.known()).toMatchObject({ list_read: true, gaps: false });
    store(1);
    store(2);
    const { gaps, copies } = await program.page();
    expect(gaps).toEqual([{ ...lost(0), open_start: true }]);
    expect(copies.map(({ seq }) => seq)).toEqual([2n, 3n]);
    expect(program.live().map(({ kind }) => kind)).toEqual(["gap", "message", "message"]);
  });
}

test("a list that ended by its age is no lost one for fan-out", async () => {
  const { service, program, store, pass } = bench();
  await program.signIn();
  await pass(73 * HOUR);
  await program.stored({ whole: true, add: [A] });
  store(1);
  expect((await program.page()).gaps).toHaveLength(1);
  expect(program.live().map(({ kind }) => kind)).toEqual(["message"]);
  expect(service.gaps(SESSION)).toHaveLength(1);
});

test("a list of 72 hours that was renewed meanwhile still copies what a held fan-out reads later", async () => {
  const { service, program, store, pass } = bench();
  const base = await program.signIn();
  service.holdFanout(true);
  await pass(71 * HOUR);
  await program.known();
  store(1);
  await program.stored({ start: false, base, add: [B] });
  await pass(HOUR);
  store(2);
  service.holdFanout(false);
  expect((await program.page()).copies.map(({ list_seq }) => list_seq)).toEqual([1n, 3n]);
});
